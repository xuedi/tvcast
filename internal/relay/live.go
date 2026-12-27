package relay

// Live channels. A live ticket is bound to a channel's stream
// URL instead of a FileFin file. VLC plays the upstream mirrored under the ticket:
//
//	/s/<ticket>/u/<scheme>/<host>/<path>?<query>  →  <scheme>://<host>/<path>?<query>
//
// so that a playlist's relative names (most of Das Erste's and ZDF's) resolve under the ticket by
// themselves and pass unchanged. What a playlist names by an absolute URL or a root path (ZDF's
// variants, audio and subtitle lists) is rewritten into that form as the playlist streams through,
// line by line. Redirects go to VLC, rewritten the same way, so relative names keep resolving
// against where the playlist really is.
//
// The relay is the TV's only way out of its network (the FRITZ!Box blocks the rest), so it must
// not become a proxy to anywhere: a live ticket passes only the hosts the channel's URL and its own
// playlists and redirects named, and the connection refuses loopback, private, link-local and
// multicast addresses unless the channel's own host is one (a stream on the LAN the owner added).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// LivePrefix is the path under a live ticket that mirrors the upstream.
const LivePrefix = "u/"

// IssueLive makes a ticket for the stream at channelURL and returns its id and the path under it
// VLC plays (the channel URL mirrored, LivePrefix…). VLC gets one of the channel's audio tracks:
// the one named audio, or the normal one when audio is "" or the channel has none of that name.
func (r *Relay) IssueLive(channelURL, audio string) (string, string, error) {
	id, p, err := r.issueMirror(channelURL, nil, 0)
	if err == nil {
		r.note(id, func(t *ticket) { t.audio = audio })
	}
	return id, p, err
}

// Audio is the audio tracks live ticket id's channel offers, by the broadcaster's names, and the
// one VLC got. None before VLC has asked for the playlist, or when it names no tracks.
func (r *Relay) Audio(id string) (tracks []string, playing string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tickets[id]; ok {
		return t.tracks, t.playing
	}
	return nil, ""
}

// IssueVideo makes a ticket like IssueLive for a video from the web (YouTube, found by yt-dlp):
// only hosts under domains pass, never a local one, and an HLS master playlist reaches VLC cut to
// its H.264 variants whose picture's shorter side is at most maxHeight (VLC would otherwise climb
// to the largest, 4K VP9 on YouTube, and read every variant's playlist before the first picture).
func (r *Relay) IssueVideo(streamURL string, maxHeight int, domains []string) (string, string, error) {
	if len(domains) == 0 {
		return "", "", errors.New("a web video needs the domains it may come from")
	}
	return r.issueMirror(streamURL, domains, maxHeight)
}

func (r *Relay) issueMirror(streamURL string, domains []string, maxHeight int) (string, string, error) {
	u, err := url.Parse(streamURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("not an http(s) stream URL: %q", streamURL)
	}
	if domains != nil && !inDomains(u.Hostname(), domains) {
		return "", "", fmt.Errorf("the stream is not on %s", strings.Join(domains, " or "))
	}
	private := domains == nil && privateHost(u.Hostname())
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, t := range r.tickets {
		if now.After(t.expires) {
			delete(r.tickets, k)
		}
	}
	r.tickets[id] = &ticket{live: true, private: private, hosts: map[string]bool{origin(u): true}, expires: now.Add(Idle),
		domains: domains, maxHeight: maxHeight, shift: domains != nil}
	return id, mirror(u), nil
}

// inDomains: host is one of domains or under one.
func inDomains(host string, domains []string) bool {
	host = strings.ToLower(host)
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// origin is scheme://host[:port], the unit a live ticket allows.
func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

// mirror is u as the path under a live ticket: u/<scheme>/<host>/<path>[?query].
func mirror(u *url.URL) string {
	p := LivePrefix + strings.ToLower(u.Scheme) + "/" + u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// unmirror is the upstream URL of a path under a live ticket (escaped path, without LivePrefix).
func unmirror(p, rawQuery string) (*url.URL, error) {
	scheme, rest, ok := strings.Cut(p, "/")
	if !ok || (scheme != "http" && scheme != "https") {
		return nil, errors.New("not a mirrored URL")
	}
	host, path, _ := strings.Cut(rest, "/")
	u, err := url.Parse(scheme + "://" + host + "/" + path)
	if err != nil || u.Host == "" {
		return nil, errors.New("not a mirrored URL")
	}
	u.RawQuery = rawQuery
	return u, nil
}

// privateHost: the channel's own host is on the LAN (or this machine), so its stream may be.
func privateHost(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return blocked(a)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if blocked(a) {
			return true
		}
	}
	return false
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// blocked are the addresses a live stream from the internet may not lead to.
func blocked(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() || cgnat.Contains(a)
}

var errBlocked = errors.New("the stream leads to a local address")

// liveClient fetches live streams: no redirects followed (they go to VLC), no proxy from the
// environment, and unless private, no connection to a blocked address (checked on the address
// actually dialled, so a DNS answer cannot route around it).
func liveClient(private bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !private {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || blocked(ap.Addr()) {
				return errBlocked
			}
			return nil
		}
	}
	tr := &http.Transport{DialContext: d.DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 20,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var (
	publicClient  = liveClient(false)
	privateClient = liveClient(true)
)

// serveLive serves a path under live ticket id: p is the escaped path after "/s/<id>/".
func (r *Relay) serveLive(w http.ResponseWriter, req *http.Request, id string, t ticket, p string) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(p, LivePrefix)
	up, err := unmirror(rest, req.URL.RawQuery)
	if !ok || err != nil {
		r.log.Warn("relay: not a live path", "path", p)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !r.hostAllowed(id, origin(up)) {
		r.log.Warn("relay: host not named by the channel", "host", up.Host)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ureq, err := http.NewRequestWithContext(req.Context(), req.Method, up.String(), nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// "Range: bytes=0-" asks for everything, so it is not passed: with it Akamai answers a playlist
	// 206 and gzipped even unasked, and Go's client only unpacks what it asked
	// for itself, which it does when there is no Range.
	if rg := req.Header.Get("Range"); rg != "" && strings.ReplaceAll(rg, " ", "") != "bytes=0-" {
		ureq.Header.Set("Range", rg)
		if v := req.Header.Get("If-Range"); v != "" {
			ureq.Header.Set("If-Range", v)
		}
	}
	for _, k := range []string{"If-Modified-Since", "If-None-Match"} {
		if v := req.Header.Get(k); v != "" {
			ureq.Header.Set(k, v)
		}
	}
	ureq.Header.Set("User-Agent", "tvcast")
	hc := publicClient
	if t.private {
		hc = privateClient
	} else if t.domains != nil && r.web != nil {
		hc = r.web
	}
	resp, err := hc.Do(ureq)
	if err != nil {
		if req.Context().Err() == nil {
			r.log.Warn("relay: the stream did not answer", "url", up.Redacted(), "err", err)
		}
		http.Error(w, "the stream did not answer", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	r.log.Debug("relay: live", "url", up.Redacted(), "range", ureq.Header.Get("Range"), "status", resp.StatusCode)

	for _, k := range append(passed, "Content-Encoding") { // an encoding Go's client did not unpack goes on with the bytes
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc, err := up.Parse(resp.Header.Get("Location"))
		if err != nil || (loc.Scheme != "http" && loc.Scheme != "https") {
			r.log.Warn("relay: the stream redirected to something else", "location", resp.Header.Get("Location"))
			http.Error(w, "bad redirect", http.StatusBadGateway)
			return
		}
		r.allowHosts(id, origin(loc))
		w.Header().Set("Location", "/s/"+id+"/"+mirror(loc))
		w.WriteHeader(resp.StatusCode)
		return
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		r.log.Warn("relay: the stream answered an error", "url", up.Redacted(), "status", resp.StatusCode)
	}
	if req.Method == http.MethodGet && resp.StatusCode == http.StatusOK && resp.Header.Get("Content-Encoding") == "" && isPlaylist(resp, up) {
		w.Header().Del("Content-Length") // the rewrite changes it
		var body io.Reader = resp.Body
		if b, err := io.ReadAll(io.LimitReader(resp.Body, maxLivePlaylist+1)); err == nil && len(b) <= maxLivePlaylist {
			pl := string(b)
			if t.maxHeight > 0 {
				pl = FilterMaster(pl, t.maxHeight)
			} else if t.domains == nil {
				var tracks []string
				var playing string
				if pl, tracks, playing = PickAudio(pl, t.audio); len(tracks) > 0 {
					r.note(id, func(t *ticket) { t.tracks, t.playing = tracks, playing })
				}
			}
			if ms := PlaylistLength(pl); ms > 0 { // a recording: its length, for the session
				r.note(id, func(t *ticket) { t.length = max(t.length, ms) })
			}
			body = strings.NewReader(TrimLive(pl, LiveWindow))
		} else {
			body = io.MultiReader(strings.NewReader(string(b)), resp.Body) // too long to trim: passed as it is
		}
		w.WriteHeader(resp.StatusCode)
		hosts, err := RewritePlaylist(w, body, up, "/s/"+id+"/")
		r.allowHosts(id, hosts...)
		if err != nil && req.Context().Err() == nil {
			r.log.Debug("relay: playlist copy ended", "url", up.Redacted(), "err", err)
		}
		return
	}
	w.WriteHeader(resp.StatusCode)
	if req.Method == http.MethodHead {
		return
	}
	var dst io.Writer = w
	var sh *shifter
	if t.shift && resp.Header.Get("Content-Encoding") == "" {
		start, ok := int64(0), resp.StatusCode == http.StatusOK
		if resp.StatusCode == http.StatusPartialContent {
			start, ok = rangeStart(resp.Header.Get("Content-Range"))
		}
		if ok {
			sh = newShifter(w, start, Shift, Shift)
			dst = sh
		}
	}
	_, err = io.Copy(dst, resp.Body)
	if sh != nil && err == nil {
		err = sh.Flush()
	}
	if err != nil && req.Context().Err() == nil {
		r.log.Debug("relay: copy ended", "url", up.Redacted(), "err", err)
	}
}

// hostAllowed: live ticket id may pass origin o.
func (r *Relay) hostAllowed(id, o string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tickets[id]
	return ok && t.hosts[o]
}

// allowHosts adds origins a live ticket may pass; for a web video only those under its domains.
func (r *Relay) allowHosts(id string, origins ...string) {
	if len(origins) == 0 {
		return
	}
	r.note(id, func(t *ticket) {
		for _, o := range origins {
			if t.domains != nil {
				u, err := url.Parse(o)
				if err != nil || u.Scheme != "https" || !inDomains(u.Hostname(), t.domains) {
					r.log.Warn("relay: a web video's playlist names a host outside its domains", "origin", o)
					continue
				}
			}
			t.hosts[o] = true
		}
	})
}

// FilterMaster cuts an HLS master playlist to its H.264 variants whose picture's shorter side is
// at most maxHeight (portrait videos count by their width), with their I-frame lists. A variant
// without a resolution stays. A media playlist, or a master where no variant would be left, comes
// back unchanged.
//
// Each audio group keeps one rendition, marked DEFAULT=YES: the original language, else the
// default one, else the first. YouTube lists auto-dubbed tracks next to the original with none of
// them default, so VLC may play a dub; and with dozens of dubs the master's first variant lies
// beyond what VLC reads to recognise HLS, and it does not play at all.
func FilterMaster(pl string, maxHeight int) string {
	if !strings.Contains(pl, "#EXT-X-STREAM-INF") {
		return pl
	}
	lines := strings.SplitAfter(pl, "\n")
	audio := chooseAudio(lines, rankOriginal)
	var b strings.Builder
	kept, skipURI := 0, false
	for i, line := range lines {
		l := strings.TrimSpace(line)
		switch {
		case skipURI && l != "" && !strings.HasPrefix(l, "#"):
			skipURI = false
			continue
		case strings.HasPrefix(l, "#EXT-X-MEDIA:"):
			if group, ok := audioGroup(l); ok {
				if audio[group] != i {
					continue
				}
				line = markDefault(l) + line[len(strings.TrimRight(line, "\r\n")):]
			}
		case strings.HasPrefix(l, "#EXT-X-STREAM-INF:"):
			if !variantFits(l, maxHeight) {
				skipURI = true
				continue
			}
			kept++
		case strings.HasPrefix(l, "#EXT-X-I-FRAME-STREAM-INF:"):
			if !variantFits(l, maxHeight) {
				continue
			}
		}
		b.WriteString(line)
	}
	if kept == 0 {
		return pl
	}
	return b.String()
}

// PickAudio cuts a live channel's HLS master playlist to one audio track per group, marked
// DEFAULT=YES: the one named want, else the normal one (the first default that is no audio
// description, else the first that is none). Given several, VLC may play any of them, the audio
// description too. It returns the names of all tracks and of the one kept; a playlist without
// audio tracks comes back unchanged.
func PickAudio(pl, want string) (out string, tracks []string, playing string) {
	if !strings.Contains(pl, "#EXT-X-STREAM-INF") {
		return pl, nil, ""
	}
	lines := strings.SplitAfter(pl, "\n")
	pick := chooseAudio(lines, func(tag string) int {
		name, _ := attr(tag, "NAME")
		dflt, _ := attr(tag, "DEFAULT")
		switch {
		case want != "" && name == want:
			return 4
		case describes(tag):
			return 1
		case dflt == "YES":
			return 3
		}
		return 2
	})
	var b strings.Builder
	for i, line := range lines {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "#EXT-X-MEDIA:") {
			if group, ok := audioGroup(l); ok {
				name, _ := attr(l, "NAME")
				if name != "" && !slices.Contains(tracks, name) {
					tracks = append(tracks, name)
				}
				if pick[group] != i {
					continue
				}
				if playing == "" {
					playing = name
				}
				line = markDefault(l) + line[len(strings.TrimRight(line, "\r\n")):]
			}
		}
		b.WriteString(line)
	}
	return b.String(), tracks, playing
}

// describes: an audio description track, by its CHARACTERISTICS or, as not every broadcaster sets
// them, its NAME ("Audiodeskription", "Audio-Deskription", "Audio description").
func describes(tag string) bool {
	if c, _ := attr(tag, "CHARACTERISTICS"); strings.Contains(c, "describes-video") {
		return true
	}
	name, _ := attr(tag, "NAME")
	name = strings.NewReplacer("-", "", " ", "").Replace(strings.ToLower(name))
	return strings.Contains(name, "audiodes") || strings.Contains(name, "descripti")
}

// audioGroup is the GROUP-ID of an EXT-X-MEDIA line of TYPE=AUDIO.
func audioGroup(tag string) (string, bool) {
	if t, _ := attr(tag, "TYPE"); t != "AUDIO" {
		return "", false
	}
	return attr(tag, "GROUP-ID")
}

// rankOriginal prefers the original language, then the DEFAULT=YES rendition.
func rankOriginal(tag string) int {
	if originalAudio(tag) {
		return 3
	}
	if v, _ := attr(tag, "DEFAULT"); v == "YES" {
		return 2
	}
	return 1
}

// chooseAudio is, for each audio group, the line index of the rendition to keep: the one rankOf
// gives the highest rank (from 1), the first of equals.
func chooseAudio(lines []string, rankOf func(tag string) int) map[string]int {
	pick, rank := map[string]int{}, map[string]int{}
	for i, line := range lines {
		l := strings.TrimSpace(line)
		if !strings.HasPrefix(l, "#EXT-X-MEDIA:") {
			continue
		}
		group, ok := audioGroup(l)
		if !ok {
			continue
		}
		if r := rankOf(l); r > rank[group] {
			pick[group], rank[group] = i, r
		}
	}
	return pick
}

// originalAudio: YouTube marks the rendition in the original language, in YT-EXT-XTAGS (base64 of
// "acont" = "original") and at the end of its NAME.
func originalAudio(tag string) bool {
	if x, ok := attr(tag, "YT-EXT-XTAGS"); ok {
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding, base64.StdEncoding, base64.URLEncoding} {
			if b, err := enc.DecodeString(x); err == nil {
				if bytes.Contains(b, []byte("acont")) {
					return bytes.Contains(b, []byte("original"))
				}
				break
			}
		}
	}
	name, _ := attr(tag, "NAME")
	return strings.HasSuffix(strings.ToLower(name), "original")
}

// markDefault sets DEFAULT=YES on a tag line, and AUTOSELECT=YES where it says NO (a default must
// be selectable).
func markDefault(tag string) string {
	tag = autoselectNo.ReplaceAllString(tag, "${1}AUTOSELECT=YES")
	if _, ok := attr(tag, "DEFAULT"); !ok {
		return tag + ",DEFAULT=YES"
	}
	return defaultAttr.ReplaceAllString(tag, "${1}DEFAULT=YES")
}

var (
	defaultAttr  = regexp.MustCompile(`([:,])DEFAULT=[A-Z]+`)
	autoselectNo = regexp.MustCompile(`([:,])AUTOSELECT=NO`)
)

// variantFits: a variant tag's CODECS has H.264 video (or names no video codec) and its
// RESOLUTION's shorter side is at most maxHeight.
func variantFits(tag string, maxHeight int) bool {
	if codecs, ok := attr(tag, "CODECS"); ok {
		video := false
		h264 := false
		for _, c := range strings.Split(codecs, ",") {
			c = strings.TrimSpace(c)
			switch {
			case strings.HasPrefix(c, "avc1") || strings.HasPrefix(c, "avc3"):
				video, h264 = true, true
			case !strings.HasPrefix(c, "mp4a") && !strings.HasPrefix(c, "ac-3") && !strings.HasPrefix(c, "ec-3") && !strings.HasPrefix(c, "opus"):
				video = true
			}
		}
		if video && !h264 {
			return false
		}
	}
	if res, ok := attr(tag, "RESOLUTION"); ok {
		w, h, _ := strings.Cut(res, "x")
		wi, err1 := strconv.Atoi(w)
		hi, err2 := strconv.Atoi(h)
		if err1 == nil && err2 == nil && min(wi, hi) > maxHeight {
			return false
		}
	}
	return true
}

// attr is an attribute's value in an HLS tag line, quoted or not.
func attr(tag, name string) (string, bool) {
	_, list, ok := strings.Cut(tag, ":")
	if !ok {
		return "", false
	}
	for list != "" {
		k, rest, ok := strings.Cut(list, "=")
		if !ok {
			return "", false
		}
		var v string
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				return "", false
			}
			v, rest = rest[1:end+1], rest[end+2:]
		} else {
			v, rest, _ = strings.Cut(rest, ",")
			rest = "," + rest
		}
		if strings.TrimSpace(k) == name {
			return v, true
		}
		list = strings.TrimPrefix(rest, ",")
	}
	return "", false
}

// isPlaylist: an HLS playlist, by its type or, for a server that types it loosely, its name.
func isPlaylist(resp *http.Response, u *url.URL) bool {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	mt = strings.ToLower(mt)
	return strings.Contains(mt, "mpegurl") || ((mt == "" || mt == "text/plain" || mt == "application/octet-stream") && strings.HasSuffix(u.Path, ".m3u8"))
}

// RewritePlaylist copies an HLS playlist from src to dst line by line. Every URI given by an
// absolute URL or a root path (a URI line, or a URI="…" attribute) becomes the mirrored path
// under prefix ("/s/<ticket>/"); relative ones stay, they resolve under the ticket as they are.
// It returns the origins it named, for the ticket to allow. Lines of any length pass; nothing is
// held beyond one line, so a 3-hour live window costs no memory.
func RewritePlaylist(dst io.Writer, src io.Reader, base *url.URL, prefix string) ([]string, error) {
	seen := map[string]bool{}
	var hosts []string
	fix := func(ref string) string {
		if !needsRewrite(ref) {
			return ref
		}
		u, err := base.Parse(ref)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ref // another scheme (a DRM key, say): left as it is, the TV cannot reach it anyway
		}
		if o := origin(u); !seen[o] {
			seen[o] = true
			hosts = append(hosts, o)
		}
		return prefix + mirror(u)
	}
	rd := bufio.NewReaderSize(src, 64<<10)
	for {
		line, err := rd.ReadString('\n')
		if len(line) > 0 {
			out := line
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(trimmed, "#"):
				if strings.Contains(trimmed, `URI="`) {
					out = rewriteAttrs(trimmed, fix) + line[len(trimmed):]
				}
			case strings.TrimSpace(trimmed) != "":
				out = fix(strings.TrimSpace(trimmed)) + line[len(trimmed):]
			}
			if _, werr := io.WriteString(dst, out); werr != nil {
				return hosts, werr
			}
		}
		if err == io.EOF {
			return hosts, nil
		}
		if err != nil {
			return hosts, err
		}
	}
}

// needsRewrite: an absolute URL, a scheme-relative one, or a root path.
func needsRewrite(ref string) bool {
	return strings.HasPrefix(ref, "/") || strings.Contains(strings.SplitN(ref, "/", 2)[0], ":")
}

// rewriteAttrs applies fix to every URI="…" in a tag line.
func rewriteAttrs(line string, fix func(string) string) string {
	var b strings.Builder
	for {
		i := strings.Index(line, `URI="`)
		if i < 0 {
			b.WriteString(line)
			return b.String()
		}
		b.WriteString(line[:i+5])
		line = line[i+5:]
		j := strings.IndexByte(line, '"')
		if j < 0 {
			b.WriteString(line)
			return b.String()
		}
		b.WriteString(fix(line[:j]))
		line = line[j:]
	}
}

// Probe fetches a channel's stream URL as the relay would (the same clients, so a public channel
// that leads to a local address fails here too) and says what it found: "HLS, 4 qualities", "HLS,
// one quality", or the type of a plain stream. For the settings page's Verify; redirects are
// followed (up to 5) here, as VLC would follow them through the relay.
func Probe(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("not an http(s) URL")
	}
	hc := publicClient
	if privateHost(u.Hostname()) {
		hc = privateClient
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 6 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "tvcast")
		resp, err := hc.Do(req)
		if err != nil {
			if errors.Is(err, errBlocked) {
				return "", errors.New("it leads to a local address, which a stream from the internet may not")
			}
			return "", fmt.Errorf("no answer: %v", err)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc, err := u.Parse(resp.Header.Get("Location"))
			resp.Body.Close()
			if err != nil {
				return "", errors.New("a bad redirect")
			}
			u = loc
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("it answers %s", resp.Status)
		}
		if !isPlaylist(resp, u) {
			mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if mt == "" {
				mt = "no type"
			}
			return "a plain stream (" + mt + ")", nil
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		pl := string(b)
		switch n := strings.Count(pl, "#EXT-X-STREAM-INF"); {
		case !strings.HasPrefix(strings.TrimSpace(pl), "#EXTM3U"):
			return "", errors.New("typed as a playlist, but it is not one")
		case n > 1:
			return fmt.Sprintf("HLS, %d qualities", n), nil
		case n == 1:
			return "HLS, one quality", nil
		case strings.Contains(pl, "#EXT-X-ENDLIST"):
			return "HLS, a recording (it ends), not a live stream", nil
		}
		return "HLS, one quality", nil
	}
	return "", errors.New("too many redirects")
}

// LiveWindow is how much of a live media playlist the TV gets: the newest segments covering at
// least this long. The broadcasters list 2-3 hours (3600-5400 segments), and VLC on the TV needs
// about 1.3 ms a line to take a playlist in, once for each of video, audio and subtitles, before
// the first picture: ZDF took 37 s to show one, arte (300 lines) 7 s. Pausing a
// live channel for longer than this loses the place.
const LiveWindow = 5 * time.Minute

// maxLivePlaylist is the most of a playlist read to trim it; a larger one passes untrimmed.
const maxLivePlaylist = 8 << 20

// segmentTags open or belong to a media segment: where the header ends.
var segmentTags = []string{"#EXTINF", "#EXT-X-PROGRAM-DATE-TIME", "#EXT-X-DISCONTINUITY", "#EXT-X-KEY",
	"#EXT-X-MAP", "#EXT-X-BYTERANGE", "#EXT-X-GAP", "#EXT-X-DATERANGE", "#EXT-X-CUE"}

func isSegmentTag(l string) bool {
	for _, t := range segmentTags {
		if strings.HasPrefix(l, t) && !strings.HasPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE") {
			return true
		}
	}
	return false
}

// TrimLive cuts a live media playlist to its newest segments covering at least keep (and at least
// three), so that it stays valid: #EXT-X-MEDIA-SEQUENCE and #EXT-X-DISCONTINUITY-SEQUENCE count the
// segments and discontinuities cut, and the last #EXT-X-KEY and #EXT-X-MAP before the cut are
// carried to the first segment kept. A master playlist, a finished one (#EXT-X-ENDLIST) or a short
// one comes back unchanged.
func TrimLive(pl string, keep time.Duration) string {
	if strings.Contains(pl, "#EXT-X-ENDLIST") || strings.Contains(pl, "#EXT-X-STREAM-INF") || !strings.Contains(pl, "#EXTINF") {
		return pl
	}
	type segment struct {
		lines     []string
		dur       float64
		disc      bool
		key, mapp string
	}
	lines := strings.SplitAfter(pl, "\n")
	var header, pending []string
	var segs []segment
	inHeader := true
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if inHeader && !isSegmentTag(l) && (l == "" || strings.HasPrefix(l, "#")) {
			header = append(header, line)
			continue
		}
		inHeader = false
		pending = append(pending, line)
		if l != "" && !strings.HasPrefix(l, "#") { // the URI closes the segment
			s := segment{lines: pending}
			for _, p := range pending {
				p = strings.TrimSpace(p)
				switch {
				case strings.HasPrefix(p, "#EXTINF:"):
					v, _, _ := strings.Cut(strings.TrimPrefix(p, "#EXTINF:"), ",")
					s.dur, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
				case p == "#EXT-X-DISCONTINUITY":
					s.disc = true
				case strings.HasPrefix(p, "#EXT-X-KEY"):
					s.key = p
				case strings.HasPrefix(p, "#EXT-X-MAP"):
					s.mapp = p
				}
			}
			segs = append(segs, s)
			pending = nil
		}
	}
	tail := pending // after the last segment
	first, sum := len(segs), 0.0
	for first > 0 && (sum < keep.Seconds() || len(segs)-first < 3) {
		first--
		sum += segs[first].dur
	}
	if first == 0 {
		return pl
	}
	discs, key, mapp := 0, "", ""
	for _, s := range segs[:first] {
		if s.disc {
			discs++
		}
		if s.key != "" {
			key = s.key
		}
		if s.mapp != "" {
			mapp = s.mapp
		}
	}
	nl := "\n"
	if strings.Contains(pl, "\r\n") {
		nl = "\r\n"
	}
	var b strings.Builder
	discDone := discs == 0
	for _, h := range header {
		l := strings.TrimSpace(h)
		switch {
		case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(l, "#EXT-X-MEDIA-SEQUENCE:")), 10, 64)
			fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d%s", n+int64(first), nl)
			continue
		case strings.HasPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE:"):
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(l, "#EXT-X-DISCONTINUITY-SEQUENCE:")), 10, 64)
			fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY-SEQUENCE:%d%s", n+int64(discs), nl)
			discDone = true
			continue
		}
		b.WriteString(h)
		if l == "#EXTM3U" {
			if !strings.Contains(pl, "#EXT-X-MEDIA-SEQUENCE:") {
				fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d%s", first, nl)
			}
			if !discDone && !strings.Contains(pl, "#EXT-X-DISCONTINUITY-SEQUENCE:") {
				fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY-SEQUENCE:%d%s", discs, nl)
				discDone = true
			}
		}
	}
	kept := segs[first]
	if key != "" && kept.key == "" {
		b.WriteString(key + nl)
	}
	if mapp != "" && kept.mapp == "" {
		b.WriteString(mapp + nl)
	}
	for _, s := range segs[first:] {
		for _, l := range s.lines {
			b.WriteString(l)
		}
	}
	for _, l := range tail {
		b.WriteString(l)
	}
	return b.String()
}
