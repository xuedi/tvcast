// Package relay is the stream path the TV's VLC plays from: /s/<ticket>/api/media/<id>/file/<n>
// and the HLS files under it. A ticket is made when "play" is pressed, is bound to one media file,
// and dies after a while unused or when the next play or a stop revokes it. The relay adds the
// FileFin token, passes Range through, streams without buffering, and passes 206/307/503 on.
//
// FileFin's 307 to HLS names an absolute path (/api/media/<id>/file/<n>/hls/index.m3u8); the
// relay rewrites it under the ticket, or VLC would ask tvcast for a path without one. The
// playlist's segment names are relative and resolve under the ticket by themselves.
//
// A FileFin transcode's segments reach VLC with their timestamps moved to the playlist's time
// (shift.go): the amounts are read once per ticket, from the first whole segment the TV asks for
// and where the playlist puts it, and then hold for every segment of that play (FileFin's
// restarts after a seek keep its offset).
//
// The relay also notes two things about each ticket's stream for the play session (Info): the
// length of an HLS file, the sum of its playlist's #EXTINF (FileFin lists every segment up front),
// and whether a direct file was last read through to its last byte, which is how VLC's natural
// end of a file without a known length shows. Neither reads
// the media itself: the playlist is text FileFin wrote, the other a byte count. And it notes
// whether the TV asked for the stream at all, and the last other address that asked for it and
// was refused: the reason a play VLC never showed did not start.
package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Upstream is FileFin's raw authenticated GET (filefin.Client.Raw).
type Upstream interface {
	Raw(ctx context.Context, path, rawQuery string, hdr http.Header) (*http.Response, error)
}

type ticket struct {
	mediaID string
	file    int
	expires time.Time

	live    bool            // a live channel or a web video (live.go), not a FileFin file
	private bool            // the channel's own host is local: its stream may be
	hosts   map[string]bool // live: the origins it may pass; read and grown under Relay.mu
	audio   string          // a live channel: the audio track asked for, "" = the normal one
	tracks  []string        // ... the audio tracks its master playlist names
	playing string          // ... the one VLC got

	domains   []string // a web video: only hosts under these may be passed
	maxHeight int      // a web video: the HLS master is cut to H.264 variants up to this
	shift     bool     // a web video: segments' timestamps are moved by Shift (shift.go)

	starts map[string]int64 // FileFin HLS: each segment's start in its playlist, 90 kHz
	moved  bool             // FileFin HLS: the timestamp amounts below were read
	pesBy  int64            // ... added to every segment's PES timestamps, 90 kHz (0: left alone)
	pcrBy  int64            // ... added to every segment's PCR
	length int64            // ms, from the HLS playlist; 0 = not seen
	reads  uint64           // responses begun, so only the latest one sets eof
	eof    bool             // the latest response of the file went through to its last byte

	fetched bool   // the TV asked for the stream at least once
	refused string // the last address asked for the stream and refused: not the TV's
}

// Info is what the relay saw of a ticket's stream.
type Info struct {
	Length      int64  // ms, the HLS playlist's sum; 0 = not known
	EOF         bool   // the direct file was last read through to its end
	Fetched     bool   // the TV asked for it at least once
	RefusedFrom string // the last address that asked for it and was refused (not the TV's)
}

// Info tells what the relay saw of ticket id's stream; false once the ticket is gone (a Stop or
// a new play revokes it).
func (r *Relay) Info(id string) (Info, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tickets[id]; ok {
		return Info{Length: t.length, EOF: t.eof, Fetched: t.fetched, RefusedFrom: t.refused}, true
	}
	return Info{}, false
}

// refuse notes that ip, not the TV, asked for ticket id's stream: when it is a live ticket, the TV
// may have a new address. Logged once per ticket and address; other paths every time.
func (r *Relay) refuse(id, ip string) {
	r.mu.Lock()
	t, ok := r.tickets[id]
	first := ok && t.refused != ip
	if ok {
		t.refused = ip
	}
	r.mu.Unlock()
	switch {
	case first:
		r.log.Warn("relay: a ticket's stream asked for from an address that is not the TV's", "client", ip)
	case !ok:
		r.log.Warn("relay: refused a client that is not the TV", "client", ip)
	}
}

// note changes ticket id under the lock, if it still exists.
func (r *Relay) note(id string, f func(t *ticket)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tickets[id]; ok {
		f(t)
	}
}

// Idle is how long a ticket lives unused. VLC asks again at least every segment, or on a seek.
const Idle = 4 * time.Hour

// SegmentWait is how long the relay keeps asking FileFin for an HLS segment it answers 503 for.
// After a seek FileFin restarts its transcode there, and a segment is "not made yet" for a few
// seconds; FileFin's own clients retry, VLC gives up and ends the stream.
const SegmentWait = 30 * time.Second

type Relay struct {
	up    Upstream
	log   *slog.Logger
	allow func(ip string) bool // nil: every client
	now   func() time.Time
	retry time.Duration // the wait between asks for a segment FileFin has not made yet
	web   *http.Client  // tests: the client for web videos (nil = the public one)

	mu      sync.Mutex
	tickets map[string]*ticket
}

// New makes a relay. allow, if not nil, says which client addresses may use it (the TV's).
func New(up Upstream, log *slog.Logger, allow func(ip string) bool) *Relay {
	return &Relay{up: up, log: log, allow: allow, now: time.Now, retry: time.Second, tickets: map[string]*ticket{}}
}

// Issue makes a ticket for one media file and returns its id, 128 random bits in hex.
func (r *Relay) Issue(mediaID string, file int) string {
	b := make([]byte, 16)
	rand.Read(b) // never fails (crypto/rand, Go 1.24+)
	id := hex.EncodeToString(b)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, t := range r.tickets {
		if now.After(t.expires) {
			delete(r.tickets, k)
		}
	}
	r.tickets[id] = &ticket{mediaID: mediaID, file: file, expires: now.Add(Idle)}
	return id
}

// RevokeAll ends every ticket: a new play or a stop.
func (r *Relay) RevokeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.tickets)
}

// Keep ends every ticket but id: a subtitle switch, once VLC plays the new ticket (or, when the
// switch failed, still the old one).
func (r *Relay) Keep(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.tickets {
		if k != id {
			delete(r.tickets, k)
		}
	}
}

func (r *Relay) lookup(id string) (ticket, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tickets[id]
	if !ok {
		return ticket{}, false
	}
	now := r.now()
	if now.After(t.expires) {
		delete(r.tickets, id)
		return ticket{}, false
	}
	t.expires = now.Add(Idle)
	t.fetched = true
	return *t, true
}

var hlsName = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(m3u8|ts|m4s|mp4)$`)

// passed are the response headers VLC gets from FileFin's answer.
var passed = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges",
	"Last-Modified", "Etag", "Cache-Control", "Retry-After"}

// ServeHTTP serves GET (and HEAD) /s/<ticket>/<FileFin path>.
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip, _, _ := net.SplitHostPort(req.RemoteAddr)
	id, upath, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/s/"), "/")
	if r.allow != nil && !r.allow(ip) {
		r.refuse(id, ip)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	t, ok := r.lookup(id)
	if !ok {
		r.log.Warn("relay: unknown or expired ticket", "client", ip)
		http.NotFound(w, req)
		return
	}
	if t.live {
		r.serveLive(w, req, id, t, strings.TrimPrefix(req.URL.EscapedPath(), "/s/"+id+"/"))
		return
	}
	prefix := fmt.Sprintf("api/media/%s/file/%d", t.mediaID, t.file)
	if upath != prefix {
		seg, isHLS := strings.CutPrefix(upath, prefix+"/hls/")
		if !isHLS || !hlsName.MatchString(seg) {
			r.log.Warn("relay: path outside the ticket's file", "path", upath)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	hdr := http.Header{}
	for _, k := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match"} {
		if v := req.Header.Get(k); v != "" {
			hdr.Set(k, v)
		}
	}
	resp, err := r.fetch(req.Context(), upath, hdr, isSegment(upath))
	if err != nil {
		if req.Context().Err() == nil {
			r.log.Warn("relay: FileFin did not answer", "path", upath, "err", err)
		}
		http.Error(w, "FileFin did not answer", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	r.log.Debug("relay", "path", upath, "range", hdr.Get("Range"), "status", resp.StatusCode)

	for _, k := range passed {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc, ok := rewrite(resp.Header.Get("Location"), id, prefix)
		if !ok {
			r.log.Warn("relay: FileFin redirected outside the file", "location", resp.Header.Get("Location"))
			http.Error(w, "redirect outside the media file", http.StatusBadGateway)
			return
		}
		w.Header().Set("Location", loc)
	}
	// 503 is a segment not ready yet, 416 VLC probing past the end of a file: both routine.
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusServiceUnavailable &&
		resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		r.log.Warn("relay: FileFin answered an error", "path", upath, "status", resp.StatusCode)
	}
	if req.Method == http.MethodGet && resp.StatusCode == http.StatusOK && strings.HasSuffix(upath, ".m3u8") {
		r.playlist(w, resp, id, upath)
		return
	}
	w.WriteHeader(resp.StatusCode)
	if req.Method == http.MethodHead {
		return
	}
	var body io.Reader = resp.Body
	var dst io.Writer = w
	var sh *shifter
	if seg, ok := strings.CutPrefix(upath, prefix+"/hls/"); ok && strings.HasSuffix(seg, ".ts") && resp.Header.Get("Content-Encoding") == "" {
		body, sh = r.toPlaylistTime(id, seg, resp, w)
		if sh != nil {
			dst = sh
		}
	}
	// The direct file: does this response run to the file's last byte, and is it the latest one?
	toEnd, seq := false, uint64(0)
	if upath == prefix && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent) {
		toEnd = resp.StatusCode == http.StatusOK || reachesEnd(resp.Header.Get("Content-Range"))
		r.note(id, func(t *ticket) { t.reads++; seq = t.reads; t.eof = false })
	}
	// Copy straight through; http's own 4 KiB writer buffer is all the buffering there is.
	_, err = io.Copy(dst, body)
	if sh != nil && err == nil {
		err = sh.Flush()
	}
	if err != nil && req.Context().Err() == nil {
		r.log.Debug("relay: copy ended", "path", upath, "err", err)
	}
	if err == nil && toEnd && seq > 0 {
		r.note(id, func(t *ticket) {
			if t.reads == seq {
				t.eof = true
			}
		})
		r.log.Debug("relay: the file was read to its end", "path", upath)
	}
}

// reachesEnd: a Content-Range "bytes a-b/total" whose b is the file's last byte.
func reachesEnd(cr string) bool {
	rng, total, ok := strings.Cut(strings.TrimPrefix(cr, "bytes "), "/")
	_, last, ok2 := strings.Cut(rng, "-")
	n, err1 := strconv.ParseInt(total, 10, 64)
	b, err2 := strconv.ParseInt(last, 10, 64)
	return ok && ok2 && err1 == nil && err2 == nil && b == n-1
}

// maxPlaylist is the most of a playlist read to sum it; a longer one is passed on unsummed.
const maxPlaylist = 1 << 20

// playlist passes an HLS playlist on unchanged and notes the sum of its #EXTINF when it is a
// whole VOD list (#EXT-X-ENDLIST). It is a few kB of text, read once into memory.
func (r *Relay) playlist(w http.ResponseWriter, resp *http.Response, id, upath string) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylist+1))
	w.WriteHeader(resp.StatusCode)
	w.Write(body)
	if err != nil {
		return
	}
	if len(body) > maxPlaylist {
		io.Copy(w, resp.Body)
		return
	}
	if ms := PlaylistLength(string(body)); ms > 0 {
		r.note(id, func(t *ticket) { t.length = ms })
		r.log.Debug("relay: playlist length", "path", upath, "ms", ms)
	}
	if starts := SegmentStarts(string(body)); len(starts) > 0 {
		r.note(id, func(t *ticket) { t.starts = starts })
	}
}

// tsHead is how much of the first segment is read to find where its timestamps start.
const tsHead = 64 << 10

// toPlaylistTime returns what to copy of FileFin segment seg and the shifter that moves its
// timestamps to the playlist's time; no shifter when they are there already or cannot be told.
func (r *Relay) toPlaylistTime(id, seg string, resp *http.Response, w io.Writer) (io.Reader, *shifter) {
	start := int64(0)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusPartialContent:
		s, ok := rangeStart(resp.Header.Get("Content-Range"))
		if !ok {
			return resp.Body, nil
		}
		start = s
	default:
		return resp.Body, nil
	}
	var body io.Reader = resp.Body
	t, ok := r.lookup(id)
	if !ok {
		return body, nil
	}
	if !t.moved {
		at, known := t.starts[seg]
		if start != 0 || !known {
			return body, nil // read only from a whole segment the playlist named
		}
		head := make([]byte, tsHead)
		n, _ := io.ReadFull(resp.Body, head)
		head = head[:n]
		body = io.MultiReader(bytes.NewReader(head), resp.Body)
		var pesBy, pcrBy int64
		if pes, pcr, ok := tsStart(head); ok && pes > at && pcr >= at {
			pesBy, pcrBy = at-pes, at-min(pes, pcr)
		}
		r.note(id, func(t *ticket) {
			if !t.moved {
				t.moved, t.pesBy, t.pcrBy = true, pesBy, pcrBy
			}
		})
		if t, ok = r.lookup(id); !ok {
			return body, nil
		}
		r.log.Info("relay: the stream's timestamps against its playlist", "segment", seg,
			"pes_ms", -t.pesBy/90, "pcr_ms", -t.pcrBy/90, "moved", t.pesBy != 0)
	}
	if t.pesBy == 0 && t.pcrBy == 0 {
		return body, nil
	}
	return body, newShifter(w, start, t.pesBy, t.pcrBy)
}

// SegmentStarts maps each segment a media playlist names (by its file name) to where it starts in
// the playlist, in 90 kHz ticks.
func SegmentStarts(m3u8 string) map[string]int64 {
	starts := map[string]int64{}
	var at, dur float64
	next := false
	for _, l := range strings.Split(m3u8, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "#EXTINF:"):
			v, _, _ := strings.Cut(strings.TrimPrefix(l, "#EXTINF:"), ",")
			if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
				dur, next = f, true
			}
		case l == "" || strings.HasPrefix(l, "#"):
		case next:
			name, _, _ := strings.Cut(l, "?")
			starts[path.Base(name)] = int64(math.Round(at * 90000))
			at += dur
			next = false
		}
	}
	return starts
}

// PlaylistLength is the sum of a VOD playlist's #EXTINF in ms; 0 without #EXT-X-ENDLIST (a list
// that may still grow) or without segments.
func PlaylistLength(m3u8 string) int64 {
	var sum float64
	end := false
	for _, l := range strings.Split(m3u8, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "#EXT-X-ENDLIST":
			end = true
		case strings.HasPrefix(l, "#EXTINF:"):
			v, _, _ := strings.Cut(strings.TrimPrefix(l, "#EXTINF:"), ",")
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				sum += f
			}
		}
	}
	if !end {
		return 0
	}
	return int64(sum * 1000)
}

func isSegment(upath string) bool {
	return strings.Contains(upath, "/hls/") && !strings.HasSuffix(upath, ".m3u8")
}

// fetch asks FileFin once, or for a segment, again while it answers 503, up to SegmentWait.
func (r *Relay) fetch(ctx context.Context, upath string, hdr http.Header, segment bool) (*http.Response, error) {
	deadline := r.now().Add(SegmentWait)
	for tries := 1; ; tries++ {
		resp, err := r.up.Raw(ctx, "/"+upath, "", hdr)
		if err != nil || !segment || resp.StatusCode != http.StatusServiceUnavailable || !r.now().Before(deadline) {
			if tries > 1 && err == nil {
				r.log.Info("relay: segment after waiting", "path", upath, "tries", tries, "status", resp.StatusCode)
			}
			return resp, err
		}
		resp.Body.Close()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.retry):
		}
	}
}

// rewrite maps FileFin's Location under the ticket: an absolute path inside the ticket's file is
// prefixed with /s/<ticket>, a relative one is kept, anything else is refused.
func rewrite(loc, id, prefix string) (string, bool) {
	switch {
	case loc == "":
		return "", false
	case strings.HasPrefix(loc, "/"+prefix+"/") || loc == "/"+prefix:
		return "/s/" + id + loc, true
	case !strings.HasPrefix(loc, "/") && !strings.Contains(loc, ":") && !strings.Contains(loc, ".."):
		return loc, true
	}
	return "", false
}
