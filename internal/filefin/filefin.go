// Package filefin is tvcast's client for a FileFin server: the JSON routes the page needs, and a
// raw authenticated GET the relay and the poster proxy pass through. It authenticates with a
// personal access token only (sessions die with FileFin's restarts, tokens do not).
//
// The contract is ~/Projects/FileFin/client/docs/server-api.md (server 0.29.1). Two of its
// traps shape this file: unknown paths answer 200 text/html (so a JSON route checks the content
// type), and FileFin's 307 to HLS carries an absolute path (the relay rewrites it).
package filefin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type MediaSummary struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	HasPoster bool   `json:"hasPoster"`
	Watched   bool   `json:"watched"`
}

type HomeRow struct {
	Items  []MediaSummary `json:"items"`
	Total  int            `json:"total"`
	Search string         `json:"search"`
}

type Home struct {
	Continue  HomeRow `json:"continue"`
	Favorites HomeRow `json:"favorites"`
	Completed HomeRow `json:"completed"`
	Unwatched HomeRow `json:"unwatched"`
	Recent    HomeRow `json:"recent"`
}

type Category struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Leaf     string `json:"leaf"`
	Alias    string `json:"alias"`
	ParentID int64  `json:"parentId"` // 0 = top level
	Position int    `json:"position"`
	Empty    bool   `json:"empty"`
	Media    int    `json:"media"`
}

// Display is the category's name for a tree row: its alias, else the last path segment.
func (c Category) Display() string {
	if c.Alias != "" {
		return c.Alias
	}
	return c.Leaf
}

// Subtitle is one sidecar of a file; GET …/file/{n}/sub/{Index} serves it as WebVTT.
type Subtitle struct {
	Index int      `json:"index"`
	Lang  string   `json:"lang"`  // "" = none in the file name; FileFin's player calls that "und"
	Label string   `json:"label"` // e.g. "English"
	Flags []string `json:"flags"` // qualifiers from the file name, such as "forced"
}

// Language is the subtitle's language as FileFin stores the choice: "und" when it has none.
func (s Subtitle) Language() string {
	if s.Lang == "" {
		return "und"
	}
	return s.Lang
}

// Forced: a signs-only track.
func (s Subtitle) Forced() bool { return slices.Contains(s.Flags, "forced") }

type File struct {
	Index     int        `json:"index"` // the {n} in every playback path
	Name      string     `json:"name"`
	Size      int64      `json:"size"`
	Season    int        `json:"season"`
	Episode   int        `json:"episode"`
	Ext       string     `json:"ext"`
	Transcode bool       `json:"transcode"` // FileFin's verdict: served as HLS
	Watched   bool       `json:"watched"`
	Subtitles []Subtitle `json:"subtitles"`
}

// Pair is one line of the media detail's metadata blocks.
type Pair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Media struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Year            int      `json:"year"`
	Description     string   `json:"description"`
	Plot            string   `json:"plot"`
	HasPoster       bool     `json:"hasPoster"`
	Files           []File   `json:"files"`
	Genres          []string `json:"genres"`
	Technical       []Pair   `json:"technical"` // ffprobe's of one file: Resolution, …, Duration
	Watched         bool     `json:"watched"`
	Subtitle        string   `json:"subtitle"` // the language last switched on for the item, "" = off
	ContinueIndex   int      `json:"continueIndex"`
	ContinueSeconds int      `json:"continueSeconds"`
}

// File returns the file with index n.
func (m *Media) File(n int) (File, bool) {
	for _, f := range m.Files {
		if f.Index == n {
			return f, true
		}
	}
	return File{}, false
}

// Length is the length of file n in ms, when FileFin's detail says it: the technical block's
// Duration (H:MM:SS) describes one file, so it is used only for an item with one file. 0 = not known.
func (m *Media) Length(n int) int64 {
	if len(m.Files) != 1 || m.Files[0].Index != n {
		return 0
	}
	for _, p := range m.Technical {
		if p.Key == "Duration" {
			return hms(p.Value)
		}
	}
	return 0
}

// hms is "1:09:13" (or "9:13") in ms; 0 when it is not that.
func hms(s string) int64 {
	var total int64
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0
	}
	for _, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0
		}
		total = total*60 + n
	}
	return total * 1000
}

var ErrNotFound = errors.New("not found in FileFin")

var mediaID = regexp.MustCompile(`^[0-9a-f]{6,40}$`)

// ValidID tells whether id looks like a FileFin media id (12 hex chars today).
func ValidID(id string) bool { return mediaID.MatchString(id) }

type Client struct {
	hc *http.Client

	mu    sync.RWMutex // base and token change when the settings page saves a new source
	base  *url.URL     // nil: no source set yet (a first start)
	token string
}

// ErrNoSource is the answer of a client whose source is not set yet.
var ErrNoSource = errors.New("no FileFin source is set: see Settings")

// New makes a client for the FileFin at base. It never follows redirects: the relay passes
// FileFin's 307 on to VLC, rewritten.
func New(base, token string) (*Client, error) {
	c := NewUnset()
	return c, c.Set(base, token)
}

// NewUnset makes a client without a source; every call answers ErrNoSource until Set.
func NewUnset() *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 60 * time.Second // an HLS playlist waits for FileFin's ffmpeg
	return &Client{hc: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Set points the client at another FileFin or token; "" for base unsets it. Calls already under
// way finish with the old one.
func (c *Client) Set(base, token string) error {
	var u *url.URL
	if base != "" {
		var err error
		if u, err = url.Parse(strings.TrimSuffix(base, "/")); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.base, c.token = u, token
	c.mu.Unlock()
	return nil
}

// target is the URL of path on the current source, and the token.
func (c *Client) target(path, rawQuery string) (string, string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.base == nil {
		return "", "", ErrNoSource
	}
	u := *c.base
	u.Path = c.base.Path + path
	u.RawQuery = rawQuery
	return u.String(), c.token, nil
}

// Verify asks the FileFin at base, with token, for its categories: an authenticated read that
// answers JSON only from a FileFin that takes the token. It is the settings page's check of
// values not saved yet, so it does not touch the client's own source.
func Verify(ctx context.Context, base, token string) error {
	if base == "" {
		return errors.New("no URL")
	}
	if token == "" {
		return errors.New("no token")
	}
	c, err := New(base, token)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var cs []Category
	return c.getJSON(ctx, "/api/categories", "", &cs)
}

// Raw sends an authenticated GET for path (absolute, e.g. /api/media/x/poster) and returns the
// response unread. The caller has checked path; hdr adds request headers such as Range.
func (c *Client) Raw(ctx context.Context, path, rawQuery string, hdr http.Header) (*http.Response, error) {
	target, token, err := c.target(path, rawQuery)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return c.hc.Do(req)
}

// Progress is a playback report, POST /api/media/{id}/progress: FileFin moves the resume pointer
// (only forward) and at 90 % of duration marks the file watched. position and duration are
// seconds; duration 0 moves the pointer but never marks anything watched. event is
// checkpoint, pause, stop or ended (FileFin does not use it).
func (c *Client) Progress(ctx context.Context, id string, file int, position, duration float64, event string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	return c.postJSON(ctx, "progress", "/api/media/"+id+"/progress",
		map[string]any{"file": file, "position": position, "duration": duration, "event": event})
}

var subtitlePref = regexp.MustCompile(`^[A-Za-z]{0,8}$`)

// ValidLang tells whether lang is a subtitle choice FileFin stores: letters only, at most 8, ""
// = off.
func ValidLang(lang string) bool { return subtitlePref.MatchString(lang) }

// SetSubtitle stores the item's subtitle language, POST /api/media/{id}/subtitle, the write
// FileFin's own player makes when the subtitle is switched; "" = off.
func (c *Client) SetSubtitle(ctx context.Context, id, lang string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	if !ValidLang(lang) {
		return fmt.Errorf("FileFin subtitle: not a language FileFin stores: %q", lang)
	}
	return c.postJSON(ctx, "subtitle", "/api/media/"+id+"/subtitle", map[string]string{"subtitle": lang})
}

// MaxSubtitle is the largest sidecar tvcast takes (an episode's is 60-90 kB).
const MaxSubtitle = 1 << 20

// SubtitleFile fetches sidecar k of file n of item id as WebVTT.
func (c *Client) SubtitleFile(ctx context.Context, id string, n, k int) ([]byte, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	path := fmt.Sprintf("/api/media/%s/file/%d/sub/%d", id, n, k)
	resp, err := c.Raw(ctx, path, "", nil)
	if err != nil {
		return nil, fmt.Errorf("FileFin subtitle: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("FileFin subtitle: %s", resp.Status)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "text/vtt" {
		return nil, fmt.Errorf("FileFin subtitle: not WebVTT (%s)", mt)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxSubtitle+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("FileFin subtitle: %w", err)
	case len(b) > MaxSubtitle:
		return nil, errors.New("FileFin subtitle: larger than 1 MiB")
	}
	return b, nil
}

// postJSON sends v to path and expects 204 (or 200).
func (c *Client) postJSON(ctx context.Context, what, path string, v any) error {
	body, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	target, token, err := c.target(path, "")
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("FileFin %s: %w", what, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("FileFin %s: %s: %s", what, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

func (c *Client) getJSON(ctx context.Context, path, rawQuery string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.Raw(ctx, path, rawQuery, nil)
	if err != nil {
		return fmt.Errorf("FileFin %s: %w", path, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("FileFin %s: 401: the token was refused (revoked?)", path)
	case resp.StatusCode == http.StatusServiceUnavailable:
		return fmt.Errorf("FileFin %s: 503: its library cache is unavailable (possibly rebuilding)", path)
	case resp.StatusCode != http.StatusOK:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("FileFin %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "application/json" {
		return fmt.Errorf("FileFin %s: not a FileFin API answer (%s)", path, mt)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("FileFin %s: %w", path, err)
	}
	return nil
}

func (c *Client) Home(ctx context.Context) (*Home, error) {
	var h Home
	return &h, c.getJSON(ctx, "/api/home", "", &h)
}

func (c *Client) Categories(ctx context.Context) ([]Category, error) {
	var cs []Category
	return cs, c.getJSON(ctx, "/api/categories", "", &cs)
}

func (c *Client) CategoryMedia(ctx context.Context, id int64) ([]MediaSummary, error) {
	var ms []MediaSummary
	return ms, c.getJSON(ctx, "/api/category/"+strconv.FormatInt(id, 10)+"/media", "", &ms)
}

// Search passes q through as GET /api/search's parameters (q, field, status, fav, sort, dir).
func (c *Client) Search(ctx context.Context, q url.Values) ([]MediaSummary, error) {
	var ms []MediaSummary
	return ms, c.getJSON(ctx, "/api/search", q.Encode(), &ms)
}

func (c *Client) Media(ctx context.Context, id string) (*Media, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	var m Media
	if err := c.getJSON(ctx, "/api/media/"+id, "", &m); err != nil {
		return nil, err
	}
	return &m, nil
}
