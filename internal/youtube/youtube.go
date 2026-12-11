// Package youtube finds where a YouTube video's stream is, so the relay can pass it to the TV. It
// runs yt-dlp, a program like adb, every time a video is asked for, and keeps nothing: no list,
// no history, no copies.
//
// What yt-dlp is asked for is always https://www.youtube.com/watch?v=<id>, built from an id read
// out of the link, so no other site and no other address goes to it. Of its answer tvcast uses
// the HLS master playlist (YouTube lists the audio there as renditions the variants name, so VLC
// plays sound and picture together and nothing is merged on this machine), or, when there is
// none, the best plain stream with sound and picture in one file. The stream addresses expire a
// few hours after they were asked for.
package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Domains are the hosts a YouTube stream may come from: the relay passes nothing else for it.
var Domains = []string{"googlevideo.com", "youtube.com"}

// DefaultMax is the highest quality played without a setting: 1080p.
const DefaultMax = 1080

// Timeout is how long yt-dlp may take to answer (a few seconds on a desktop, more on a small ARM
// box, and its first run of the day compiles its JavaScript solver).
const Timeout = 45 * time.Second

// Video is one video as yt-dlp found it.
type Video struct {
	ID     string
	Title  string // one line, for VLC and the page
	Length int64  // ms; 0 = not known (live)
	Live   bool   // a live stream: no seeking, no position
	Master string // the HLS master playlist; "" = none
	Direct string // without a master: a plain stream with sound and picture
	Height int    // the direct stream's height
}

// Stream is the address VLC is to play through the relay.
func (v *Video) Stream() string {
	if v.Master != "" {
		return v.Master
	}
	return v.Direct
}

// Runner runs bin with args and returns its stdout and stderr (exec by default; tests fake it).
type Runner func(ctx context.Context, bin string, args ...string) (stdout, stderr []byte, err error)

func execRun(ctx context.Context, bin string, args ...string) ([]byte, []byte, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = Env(os.Environ(), bin)
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	return out.Bytes(), errb.Bytes(), err
}

// Env is env with the folder of bin, when bin is a path, first on the PATH: yt-dlp looks for
// Deno on the PATH, and a service's PATH often lacks ~/.local/bin, where both may be.
func Env(env []string, bin string) []string {
	if !strings.Contains(bin, "/") {
		return env
	}
	dir, err := filepath.Abs(filepath.Dir(bin))
	if err != nil {
		return env
	}
	out := make([]string, 0, len(env)+1)
	found := false
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			e, found = "PATH="+dir+string(os.PathListSeparator)+v, true
		}
		out = append(out, e)
	}
	if !found {
		out = append(out, "PATH="+dir)
	}
	return out
}

// Resolver asks yt-dlp. Set gives it the program and the highest quality; without a program
// YouTube is off.
type Resolver struct {
	Run Runner // nil: exec

	mu  sync.Mutex
	bin string
	max int
}

// Set takes the yt-dlp program ("" = YouTube off) and the highest quality (0 = DefaultMax).
func (r *Resolver) Set(bin string, max int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if max <= 0 {
		max = DefaultMax
	}
	r.bin, r.max = strings.TrimSpace(bin), max
}

// On: a yt-dlp program is set.
func (r *Resolver) On() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bin != ""
}

// Max is the highest quality, the shorter side of the picture in pixels (1080 for 1080p).
func (r *Resolver) Max() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.max <= 0 {
		return DefaultMax
	}
	return r.max
}

func (r *Resolver) conf() (string, Runner) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.Run
	if run == nil {
		run = execRun
	}
	return r.bin, run
}

// ErrOff: no yt-dlp program is set.
var ErrOff = errors.New("YouTube is off: set the yt-dlp program in Settings")

// Resolve asks yt-dlp where video id's stream is.
func (r *Resolver) Resolve(ctx context.Context, id string) (*Video, error) {
	bin, run := r.conf()
	if bin == "" {
		return nil, ErrOff
	}
	if !validID.MatchString(id) {
		return nil, errors.New("not a YouTube video id")
	}
	return resolve(ctx, run, bin, id, r.Max())
}

// TestVideo is the video Settings' Verify resolves: Big Buck Bunny, the Blender Foundation's open
// film (CC BY 3.0), on its official channel.
const TestVideo = "aqz-KE-bpKQ"

// Version is what bin --version says.
func Version(ctx context.Context, run Runner, bin string) (string, error) {
	if run == nil {
		run = execRun
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, stderr, err := run(ctx, bin, "--version")
	if err != nil {
		return "", explain(ctx, bin, stderr, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Check runs bin (not the one set: the settings page's Verify tries what is in the form) for its
// version and resolves video id: what it says, or why not.
func Check(ctx context.Context, run Runner, bin, id string, max int) (version string, v *Video, err error) {
	if run == nil {
		run = execRun
	}
	if version, err = Version(ctx, run, bin); err != nil {
		return "", nil, err
	}
	v, err = resolve(ctx, run, bin, id, max)
	return version, v, err
}

func resolve(ctx context.Context, run Runner, bin, id string, max int) (*Video, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	out, stderr, err := run(ctx, bin, "-J", "--no-playlist", "--no-warnings", "--", WatchURL(id))
	if err != nil {
		return nil, explain(ctx, bin, stderr, err)
	}
	return choose(out, max)
}

// WatchURL is the one address yt-dlp is asked about for video id.
func WatchURL(id string) string { return "https://www.youtube.com/watch?v=" + id }

type info struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Duration   float64 `json:"duration"`
	IsLive     bool    `json:"is_live"`
	LiveStatus string  `json:"live_status"`
	Formats    []struct {
		FormatID    string `json:"format_id"`
		URL         string `json:"url"`
		ManifestURL string `json:"manifest_url"`
		Protocol    string `json:"protocol"`
		VCodec      string `json:"vcodec"`
		ACodec      string `json:"acodec"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
	} `json:"formats"`
}

// choose reads yt-dlp's JSON: the HLS master if there is one, else the best plain stream with
// sound and picture up to max.
func choose(out []byte, max int) (*Video, error) {
	var in info
	if err := json.Unmarshal(out, &in); err != nil {
		return nil, fmt.Errorf("yt-dlp's answer is not what tvcast reads: %v", err)
	}
	switch in.LiveStatus {
	case "is_upcoming":
		return nil, errors.New("this live stream has not started yet")
	case "post_live":
		return nil, errors.New("this live stream has just ended and is not ready to watch again yet")
	}
	v := &Video{ID: in.ID, Title: CleanTitle(in.Title), Live: in.IsLive || in.LiveStatus == "is_live"}
	if !v.Live && in.Duration > 0 {
		v.Length = int64(in.Duration * 1000)
	}
	for _, f := range in.Formats {
		if strings.HasPrefix(f.Protocol, "m3u8") && f.ManifestURL != "" && Allowed(f.ManifestURL) {
			v.Master = f.ManifestURL
			return v, nil
		}
	}
	best := -1
	for i, f := range in.Formats {
		if f.VCodec == "none" || f.VCodec == "" || f.ACodec == "none" || f.ACodec == "" ||
			(f.Protocol != "https" && f.Protocol != "http") || !Allowed(f.URL) {
			continue
		}
		if short := min(f.Width, f.Height); short > max && f.Width > 0 && f.Height > 0 {
			continue
		}
		if best < 0 || f.Height > in.Formats[best].Height {
			best = i
		}
	}
	if best < 0 {
		return nil, errors.New("YouTube gave no stream tvcast can play: no HLS, and no stream with sound and picture together")
	}
	v.Direct, v.Height = in.Formats[best].URL, in.Formats[best].Height
	return v, nil
}

// Allowed: an https address on one of the Domains.
func Allowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	return InDomains(u.Hostname(), Domains)
}

// InDomains: host is one of domains or under one.
func InDomains(host string, domains []string) bool {
	host = strings.ToLower(host)
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// explain turns a failed run into what the page says.
func explain(ctx context.Context, bin string, stderr []byte, err error) error {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, exec.ErrDot) {
		return fmt.Errorf("yt-dlp is not installed here (looked for %q)", bin)
	}
	var pe interface{ Timeout() bool }
	if ctx.Err() != nil || (errors.As(err, &pe) && pe.Timeout()) {
		return errors.New("yt-dlp did not answer in time")
	}
	msg := ""
	for _, l := range strings.Split(string(stderr), "\n") {
		if strings.HasPrefix(l, "ERROR:") {
			msg = strings.TrimSpace(strings.TrimPrefix(l, "ERROR:"))
		}
	}
	if msg == "" {
		return fmt.Errorf("yt-dlp failed (%v)", err)
	}
	msg = stripPrefix.ReplaceAllString(msg, "")
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "not a bot"):
		return errors.New("YouTube wants a sign-in to confirm this is not a bot; try again later, and keep yt-dlp up to date")
	case strings.Contains(low, "confirm your age") || strings.Contains(low, "age-restricted"):
		return errors.New("the video is age-restricted and needs a sign-in, which tvcast does not do")
	case strings.Contains(low, "private video"):
		return errors.New("the video is private")
	case strings.Contains(low, "members"):
		return errors.New("the video is for channel members only")
	case strings.Contains(low, "video unavailable") || strings.Contains(low, "not available"):
		return fmt.Errorf("YouTube says: %s", msg)
	}
	return fmt.Errorf("yt-dlp: %s (an update of yt-dlp often helps)", msg)
}

var stripPrefix = regexp.MustCompile(`^\[[a-z:]+\] [A-Za-z0-9_-]+: `)

// CleanTitle is a title VLC can show and give back: one line, no control characters, at most 120
// characters.
func CleanTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		s = strings.TrimSpace(string(r[:119])) + "…"
	}
	if s == "" {
		s = "YouTube"
	}
	return s
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// Link is what a pasted YouTube link names: the video and where to start.
type Link struct {
	ID    string
	Start int64 // ms; 0 = from the start
}

// ParseLink reads a YouTube link (watch, youtu.be, shorts, live, embed, the mobile and music
// sites, with or without https://) or a bare video id. A playlist link plays its video.
func ParseLink(raw string) (Link, bool) {
	s := strings.TrimSpace(raw)
	if validID.MatchString(s) {
		return Link{ID: s}, true
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return Link{}, false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	q := u.Query()
	var id string
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch host {
	case "youtu.be":
		id = parts[0]
	case "youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com":
		switch {
		case parts[0] == "watch":
			id = q.Get("v")
		case len(parts) >= 2 && (parts[0] == "shorts" || parts[0] == "live" || parts[0] == "embed" || parts[0] == "v"):
			id = parts[1]
		}
	default:
		return Link{}, false
	}
	if !validID.MatchString(id) {
		return Link{}, false
	}
	l := Link{ID: id}
	for _, k := range []string{"t", "start"} {
		if sec, ok := ParseTime(q.Get(k)); ok {
			l.Start = int64(sec * 1000)
			break
		}
	}
	return l, true
}

var timeParts = regexp.MustCompile(`^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s?)?$`)

// ParseTime reads a start time as YouTube writes it: 90, 90s, 1m30s, 1h2m3s; false for none.
func ParseTime(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, f > 0
	}
	m := timeParts.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	var sec float64
	for i, mul := range []float64{3600, 60, 1} {
		if m[i+1] != "" {
			n, _ := strconv.Atoi(m[i+1])
			sec += float64(n) * mul
		}
	}
	return sec, sec > 0
}
