package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xuedi/tvcast/internal/check"
	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
)

type fakeLib struct {
	media  map[string]*filefin.Media
	subErr error
	stored []string // SetSubtitle calls, "id=lang"
}

func (f *fakeLib) SubtitleFile(_ context.Context, id string, n, k int) ([]byte, error) {
	if f.subErr != nil {
		return nil, f.subErr
	}
	return []byte(fmt.Sprintf("WEBVTT %s/%d/%d", id, n, k)), nil
}
func (f *fakeLib) SetSubtitle(_ context.Context, id, lang string) error {
	f.stored = append(f.stored, id+"="+lang)
	return nil
}

func (f *fakeLib) Home(context.Context) (*filefin.Home, error) {
	return &filefin.Home{Recent: filefin.HomeRow{
		Items:  []filefin.MediaSummary{{ID: "abcdef123456", Title: "A & B", Year: 1999, HasPoster: true}},
		Total:  30,
		Search: "dir=desc&sort=added&evil=1",
	}}, nil
}
func (f *fakeLib) Categories(context.Context) ([]filefin.Category, error) {
	return []filefin.Category{{ID: 1, Leaf: "Films", Media: 2}, {ID: 2, Leaf: "Docs", ParentID: 1, Media: 1}}, nil
}
func (f *fakeLib) CategoryMedia(context.Context, int64) ([]filefin.MediaSummary, error) {
	return []filefin.MediaSummary{{ID: "abcdef123456", Title: "In Films"}}, nil
}
func (f *fakeLib) Search(_ context.Context, q url.Values) ([]filefin.MediaSummary, error) {
	return []filefin.MediaSummary{{ID: "abcdef123456", Title: "Found " + q.Get("q")}}, nil
}
func (f *fakeLib) Media(_ context.Context, id string) (*filefin.Media, error) {
	if m, ok := f.media[id]; ok {
		return m, nil
	}
	return nil, filefin.ErrNotFound
}
func (f *fakeLib) Raw(context.Context, string, string, http.Header) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/webp"}}, Body: io.NopCloser(strings.NewReader("img"))}, nil
}

type fakeTV struct {
	url, mime, title, sub string
	position              int64
	stopped               bool
	err, pushErr          error
	keys                  []string
	state                 tv.State
	stateErr              error
	pushed                []string // "name:data"
	cleaned               int
	plays                 int
	verified              []tv.Conf
}

func (t *fakeTV) Verify(_ context.Context, c tv.Conf) []check.Check {
	t.verified = append(t.verified, c)
	return []check.Check{{Name: "TV", Result: check.Pass, Text: "fake TV answers at " + c.Addr}}
}

func (t *fakeTV) Play(_ context.Context, u, m, title string, pos int64, sub string) error {
	t.url, t.mime, t.title, t.position, t.sub = u, m, title, pos, sub
	t.plays++
	return t.err
}
func (t *fakeTV) Push(_ context.Context, data []byte, name string) (string, error) {
	if t.pushErr != nil {
		return "", t.pushErr
	}
	t.pushed = append(t.pushed, name+":"+string(data))
	return tv.SubDir + "/" + name, nil
}
func (t *fakeTV) Clean(context.Context) error                { t.cleaned++; return nil }
func (t *fakeTV) Live(ctx context.Context) (tv.State, error) { return t.State(ctx) }
func (t *fakeTV) Stop(context.Context) error                 { t.stopped = true; return t.err }
func (t *fakeTV) SetVolume(_ context.Context, n int) error {
	if t.err == nil {
		t.keys = append(t.keys, fmt.Sprintf("volume=%d", n))
	}
	return t.err
}
func (t *fakeTV) Key(_ context.Context, name string) error {
	if t.err == nil {
		t.keys = append(t.keys, name)
	}
	return t.err
}
func (t *fakeTV) State(context.Context) (tv.State, error) { return t.state, t.stateErr }

type fakeTickets struct {
	issued, revoked int
	kept            []string
	live            []string // channel URLs given IssueLive
	tracks          []string // what Audio answers
	playing         string
	videos          []string // "url max domains" given IssueVideo
}

func (f *fakeTickets) IssueVideo(u string, max int, domains []string) (string, string, error) {
	f.videos = append(f.videos, fmt.Sprintf("%s %d %s", u, max, strings.Join(domains, ",")))
	return "VIDEO", "u/https/" + strings.TrimPrefix(u, "https://"), nil
}

func (f *fakeTickets) IssueLive(u, audio string) (string, string, error) {
	f.live = append(f.live, u)
	f.playing = audio
	if strings.HasPrefix(u, "ftp:") {
		return "", "", fmt.Errorf("not an http(s) stream URL: %q", u)
	}
	if len(f.live) > 1 {
		return fmt.Sprintf("LIVE%d", len(f.live)), "u/https/" + strings.TrimPrefix(u, "https://"), nil
	}
	return "LIVE", "u/https/" + strings.TrimPrefix(u, "https://"), nil
}

func (f *fakeTickets) Audio(string) ([]string, string) { return f.tracks, f.playing }

func (f *fakeTickets) Issue(string, int) string {
	f.issued++
	if f.issued == 1 {
		return "TICKET"
	}
	return fmt.Sprintf("TICKET%d", f.issued)
}
func (f *fakeTickets) RevokeAll()     { f.revoked++ }
func (f *fakeTickets) Keep(id string) { f.kept = append(f.kept, id) }

// fakeSessions keeps what session.Manager would show, without following anything.
type fakeSessions struct {
	starts    []session.Session
	replaced  int
	stopAsked int
	status    session.Status
	switches  []string
}

func (f *fakeSessions) Replace(context.Context) { f.replaced++ }
func (f *fakeSessions) Start(s session.Session) {
	f.starts = append(f.starts, s)
	f.status = session.Status{Session: s, Length: s.Length, Running: true}
}
func (f *fakeSessions) StopAsked() { f.stopAsked++ }
func (f *fakeSessions) Switch(ticket, lang, name string, on bool) bool {
	if !f.status.Running {
		return false
	}
	f.switches = append(f.switches, fmt.Sprintf("%s %s %s %v", ticket, lang, name, on))
	f.status.Ticket, f.status.Lang, f.status.SubName, f.status.SubOn = ticket, lang, name, on
	return true
}
func (f *fakeSessions) Status() (session.Status, bool) {
	return f.status, f.status.Media != "" || f.status.Live || f.status.Web
}

// testPublic is the address the TV reaches tvcast at in the tests.
const testPublic = "http://192.168.1.33:8096"

func setup(t *testing.T) (http.Handler, *fakeTV, *fakeTickets) {
	h, tv, tk, _, _ := setupAll(t)
	return h, tv, tk
}

func setupAll(t *testing.T) (http.Handler, *fakeTV, *fakeTickets, *fakeSessions, *Server) {
	t.Helper()
	lib := &fakeLib{media: map[string]*filefin.Media{
		"abcdef123456": {ID: "abcdef123456", Title: "Film", ContinueIndex: 0, ContinueSeconds: 95,
			Files:     []filefin.File{{Index: 0, Size: 3 << 30}},
			Technical: []filefin.Pair{{Key: "Duration", Value: "1:58:00"}}},
		"0123456789ab": {ID: "0123456789ab", Title: "Show", ContinueIndex: 1, ContinueSeconds: 10,
			Files: []filefin.File{{Index: 0, Season: 1, Episode: 1}, {Index: 1, Season: 1, Episode: 2, Transcode: true},
				{Index: 2, Season: 2, Episode: 1}, {Index: 3, Season: 1, Episode: 3}}},
		"fedcba987654": {ID: "fedcba987654", Title: "Harbour Watch", Subtitle: "en",
			Files: []filefin.File{
				{Index: 0, Season: 1, Episode: 1, Subtitles: []filefin.Subtitle{{Index: 0, Lang: "en", Label: "English", Flags: []string{"forced"}},
					{Index: 1, Lang: "de", Label: "Deutsch"}, {Index: 2, Lang: "en", Label: "English"}}},
				{Index: 1, Season: 1, Episode: 2, Subtitles: []filefin.Subtitle{{Index: 0, Lang: "de", Label: "Deutsch"}}},
				{Index: 2, Season: 1, Episode: 3, Subtitles: []filefin.Subtitle{{Index: 0, Lang: "en", Label: "English"}, {Index: 1}}}}},
	}}
	tv, tk, ss := &fakeTV{}, &fakeTickets{}, &fakeSessions{}
	log := slog.New(slog.DiscardHandler)
	pl := &player.Player{Lib: lib, TV: tv, Tickets: tk, Sessions: ss, Log: log}
	pl.Set(testPublic, false)
	s := &Server{Lib: lib, TV: tv, Sessions: ss, Player: pl, Relay: http.NotFoundHandler(), Version: "test", Log: log}
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return h, tv, tk, ss, s
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func post(h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPages(t *testing.T) {
	h, _, _ := setup(t)
	for path, want := range map[string]string{
		"/":                      `href="search?dir=desc&amp;sort=added">all 30 →`,
		"/browse":                `href="browse?id=1"><span>Films</span>`,
		"/browse?id=2":           `<a href="browse?id=1">Films</a> / <a href="browse?id=2">Docs</a>`,
		"/search?q=x":            "Found x",
		"/media?id=abcdef123456": "▶ Resume 1:35",
		"/healthz":               "tvcast test",
	} {
		w := get(h, path)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d, want %q in\n%s", path, w.Code, want, w.Body)
		}
	}
	if w := get(h, "/"); strings.Contains(w.Body.String(), "evil") || !strings.Contains(w.Body.String(), "A &amp; B") {
		t.Errorf("home: %s", w.Body)
	}
	// The phone layout leans on this markup: the strip with Stop on every page, the resume row marked.
	for _, path := range []string{"/", "/browse", "/search?q=x", "/media?id=abcdef123456"} {
		b := get(h, path).Body.String()
		if !strings.Contains(b, `<form action="key" method="post" class="remote keys">`) ||
			!strings.Contains(b, `<button formaction="stop" class="stopb"`) || !strings.Contains(b, `href="remote`) {
			t.Errorf("%s: no remote strip", path)
		}
	}
	if b := get(h, "/media?id=abcdef123456").Body.String(); !strings.Contains(b, `<li class="resume">`) {
		t.Errorf("media: no resume row in\n%s", b)
	}
	if w := get(h, "/media?id=ffffffffffff"); w.Code != 404 {
		t.Errorf("unknown media: %d", w.Code)
	}
	if w := get(h, "/static/style.css"); w.Code != 200 {
		t.Errorf("css: %d", w.Code)
	}
}

func TestPlayDirectWithResume(t *testing.T) {
	h, tv, tk := setup(t)
	w := post(h, "/play", url.Values{"id": {"abcdef123456"}, "file": {"0"}, "from": {"resume"}})
	if w.Code != 303 || w.Header().Get("Location") != "media?id=abcdef123456&playing=0" {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
	}
	if tv.url != "http://192.168.1.33:8096/s/TICKET/api/media/abcdef123456/file/0" || tv.mime != "video/*" ||
		tv.position != 95000 || tv.title != "Film" {
		t.Errorf("played %+v", tv)
	}
	if tk.revoked != 1 || tk.issued != 1 {
		t.Errorf("tickets %+v", tk)
	}
}

func TestPlayHLSEpisodeFromStart(t *testing.T) {
	h, tv, _ := setup(t)
	post(h, "/play", url.Values{"id": {"0123456789ab"}, "file": {"1"}, "from": {"start"}})
	if !strings.HasSuffix(tv.url, "/file/1/hls/index.m3u8") || tv.mime != "application/vnd.apple.mpegurl" ||
		tv.position != 0 || tv.title != "Show S01E02" {
		t.Errorf("played %+v", tv)
	}
}

func TestPlayErrorShownAndTicketRevoked(t *testing.T) {
	h, tv, tk := setup(t)
	tv.err = errors.New("the TV does not answer ADB")
	w := post(h, "/play", url.Values{"id": {"abcdef123456"}, "file": {"0"}})
	if !strings.Contains(w.Header().Get("Location"), "error=the+TV+does+not+answer") || tk.revoked != 2 {
		t.Fatalf("got %q %+v", w.Header().Get("Location"), tk)
	}
}

func TestStop(t *testing.T) {
	h, tv, tk := setup(t)
	w := post(h, "/stop", url.Values{"id": {"abcdef123456"}})
	if !tv.stopped || tk.revoked != 1 || w.Header().Get("Location") != "media?id=abcdef123456&stopped" {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestCrossSitePostRefused(t *testing.T) {
	h, tv, _ := setup(t)
	r := httptest.NewRequest(http.MethodPost, "/stop", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || tv.stopped {
		t.Fatalf("got %d, stopped %v", w.Code, tv.stopped)
	}
}

func fetchPost(h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Tvcast", "fetch")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestKey(t *testing.T) {
	h, fake, _ := setup(t)

	// without the script: back to the page it came from
	r := httptest.NewRequest(http.MethodPost, "/key", strings.NewReader("k=fwd30"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Referer", "http://example.com/media?id=abcdef123456")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 303 || w.Header().Get("Location") != "http://example.com/media?id=abcdef123456" {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
	}
	// a Referer from another host is not followed
	r = httptest.NewRequest(http.MethodPost, "/key", strings.NewReader("k=volup"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Referer", "https://evil.example/x")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("Location") != "remote" {
		t.Fatalf("followed %q", w.Header().Get("Location"))
	}
	// with the script: 204
	if w := fetchPost(h, "/key", url.Values{"k": {"playpause"}}); w.Code != 204 {
		t.Fatalf("fetch: %d", w.Code)
	}
	if strings.Join(fake.keys, ",") != "fwd30,volup,playpause" {
		t.Fatalf("keys %v", fake.keys)
	}
	// unknown buttons never reach the TV
	if w := post(h, "/key", url.Values{"k": {"KEYCODE_POWER"}}); w.Code != 400 || len(fake.keys) != 3 {
		t.Fatalf("unknown key: %d %v", w.Code, fake.keys)
	}
}

func TestKeyNothingPlaying(t *testing.T) {
	h, fake, _ := setup(t)
	fake.err = tv.ErrNothingPlaying
	if w := fetchPost(h, "/key", url.Values{"k": {"playpause"}}); w.Code != 409 || w.Body.String() != "Nothing is playing." {
		t.Fatalf("fetch: %d %q", w.Code, w.Body)
	}
	w := post(h, "/key", url.Values{"k": {"playpause"}})
	if w.Header().Get("Location") != "remote?error=Nothing+is+playing." {
		t.Fatalf("got %q", w.Header().Get("Location"))
	}
	if b := get(h, "/remote?error=Nothing+is+playing.").Body.String(); !strings.Contains(b, `<p class="error">Nothing is playing.</p>`) {
		t.Errorf("remote page does not show the error:\n%s", b)
	}
}

func TestStopFromScriptAndRemote(t *testing.T) {
	h, fake, _ := setup(t)
	if w := fetchPost(h, "/stop", nil); w.Code != 204 || !fake.stopped {
		t.Fatalf("fetch stop: %d", w.Code)
	}
	if w := post(h, "/stop", url.Values{"from": {"remote"}}); w.Header().Get("Location") != "remote" {
		t.Fatalf("stop from the remote page went to %q", w.Header().Get("Location"))
	}
}

func TestNow(t *testing.T) {
	h, fake, _ := setup(t)
	fake.state = tv.State{VLC: 3, Title: "A <b>", Position: 3723000, Volume: 16}
	b := get(h, "/now").Body.String()
	for _, want := range []string{`data-ms="3723000"`, "▶", "A &lt;b&gt;", "1:02:03", "🔊 16"} {
		if !strings.Contains(b, want) {
			t.Errorf("playing: no %q in %s", want, b)
		}
	}
	fake.state = tv.State{VLC: 2, Title: "A", Position: 5000, Muted: true}
	if b := get(h, "/now").Body.String(); strings.Contains(b, "data-ms") || !strings.Contains(b, "❚❚") || !strings.Contains(b, "muted") {
		t.Errorf("paused: %s", b)
	}
	fake.state = tv.State{VLC: 1, Volume: 3}
	if b := get(h, "/now").Body.String(); !strings.Contains(b, "Nothing playing.") {
		t.Errorf("stopped: %s", b)
	}
	fake.state, fake.stateErr = tv.State{}, errors.New("adb")
	if b := get(h, "/now").Body.String(); !strings.Contains(b, `class="now err"`) || !strings.Contains(b, "does not answer") {
		t.Errorf("error: %s", b)
	}
	fake.state, fake.stateErr = tv.State{DryRun: true}, nil
	if b := get(h, "/remote").Body.String(); !strings.Contains(b, "Dry run") || strings.Contains(b, `class="remote keys"`) ||
		!strings.Contains(b, `value="fwd300"`) || !strings.Contains(b, `class="remoteview"`) {
		t.Errorf("remote page: %s", b)
	}
	if w := get(h, "/static/remote.js"); w.Code != 200 {
		t.Errorf("remote.js: %d", w.Code)
	}
}

func TestNowLinksBackToTheMediaPage(t *testing.T) {
	h, fake, _ := setup(t)
	if b := get(h, "/remote").Body.String(); strings.Contains(b, `class="back"`) {
		t.Errorf("a back link before anything was played:\n%s", b)
	}
	post(h, "/play", url.Values{"id": {"0123456789ab"}, "file": {"1"}, "from": {"start"}})

	// VLC reports the title tvcast sent: linked
	fake.state = tv.State{VLC: 3, Title: "Show S01E02", Position: 1000}
	if b := get(h, "/now").Body.String(); !strings.Contains(b, `<a class="ti" href="media?id=0123456789ab">Show S01E02</a>`) {
		t.Errorf("no link in %s", b)
	}
	if b := get(h, "/remote").Body.String(); !strings.Contains(b, `<a class="back" href="media?id=0123456789ab">← Show</a>`) {
		t.Errorf("remote page: no back link in\n%s", b)
	}
	// something else plays: no link to the wrong page
	fake.state = tv.State{VLC: 3, Title: "Something else"}
	if b := get(h, "/now").Body.String(); strings.Contains(b, "<a ") {
		t.Errorf("linked another title: %s", b)
	}
	// stopped: the line has no link, the remote page still leads back
	fake.state = tv.State{VLC: 1}
	if b := get(h, "/remote").Body.String(); !strings.Contains(b, `class="back"`) || strings.Contains(b, `class="ti"`) {
		t.Errorf("stopped: %s", b)
	}
}

func TestPlayFormStartsASession(t *testing.T) {
	h, fake, _, ss, _ := setupAll(t)
	b := get(h, "/media?id=0123456789ab").Body.String()
	for _, want := range []string{`<form action="play" method="post" class="playform">`, `name="auto" value="1"`,
		`<button name="play" value="1:resume">▶ Resume 0:10</button>`, `<button name="play" value="0:start">▶ Play</button>`,
		`href="remote?id=0123456789ab" class="toremote"`} {
		if !strings.Contains(b, want) {
			t.Errorf("media page: no %q", want)
		}
	}
	if b := get(h, "/media?id=abcdef123456").Body.String(); strings.Contains(b, `name="auto"`) {
		t.Error("a film offers the next episodes")
	}

	w := post(h, "/play", url.Values{"id": {"0123456789ab"}, "play": {"1:resume"}, "auto": {"1"}})
	if w.Header().Get("Location") != "media?id=0123456789ab&playing=1" || fake.position != 10000 || fake.title != "Show S01E02" {
		t.Fatalf("got %q, played %+v", w.Header().Get("Location"), fake)
	}
	if ss.replaced != 1 || len(ss.starts) != 1 {
		t.Fatalf("sessions %+v", ss)
	}
	got := ss.starts[0]
	if got.Media != "0123456789ab" || got.File != 1 || got.Label != "S01E02" || got.Next != "S01E03" ||
		got.Sent != "Show S01E02" || got.Ticket != "TICKET" || got.Autoplay != session.AutoplayMax || got.Length != 0 {
		t.Errorf("session %+v", got)
	}
	// a film: its length from FileFin's technical block, no autoplay even if asked
	post(h, "/play", url.Values{"id": {"abcdef123456"}, "play": {"0:start"}, "auto": {"1"}})
	if got := ss.starts[1]; got.Length != 7080000 || got.Autoplay != 0 || got.Next != "" || fake.position != 0 {
		t.Errorf("film session %+v", got)
	}
}

func TestNextFile(t *testing.T) {
	_, _, _, _, s := setupAll(t)
	m, _ := s.Lib.Media(context.Background(), "0123456789ab")
	for n, want := range map[int]int{0: 1, 1: 3, 3: 2} { // S01E01, S01E02, S01E03, S02E01
		if f, ok := player.NextFile(m, n); !ok || f.Index != want {
			t.Errorf("after %d: %d %v, want %d", n, f.Index, ok, want)
		}
	}
	if _, ok := player.NextFile(m, 2); ok {
		t.Error("a next after the last")
	}
}

func TestNextEpisode(t *testing.T) {
	h, fake, _, ss, _ := setupAll(t)
	if w := fetchPost(h, "/next", nil); w.Code != 409 || w.Body.String() != "There is no next episode." {
		t.Fatalf("nothing played: %d %q", w.Code, w.Body)
	}
	post(h, "/play", url.Values{"id": {"0123456789ab"}, "play": {"1:start"}})
	b := get(h, "/remote").Body.String()
	if !strings.Contains(b, `formaction="next"`) || !strings.Contains(b, "Next episode: S01E03") {
		t.Errorf("remote page: no next button in\n%s", b)
	}
	if w := post(h, "/next", nil); w.Header().Get("Location") != "remote" {
		t.Fatalf("next: %q", w.Header().Get("Location"))
	}
	if fake.title != "Show S01E03" || fake.position != 0 || ss.replaced != 2 {
		t.Errorf("played %+v, sessions %+v", fake, ss)
	}
	// with autoplay on, a press starts the row over
	ss.status.Autoplay, ss.status.Chain = 0, 3
	fetchPost(h, "/next", nil)
	if got := ss.starts[len(ss.starts)-1]; got.Label != "S02E01" || got.Autoplay != session.AutoplayMax || got.Chain != 0 {
		t.Errorf("after a press: %+v", got)
	}
	if w := fetchPost(h, "/next", nil); w.Code != 409 {
		t.Errorf("after the last: %d", w.Code)
	}
}

func TestAutoplay(t *testing.T) {
	_, fake, _, ss, s := setupAll(t)
	prev := session.Session{Media: "0123456789ab", File: 1, Next: "S01E03", Autoplay: 3}
	fake.state = tv.State{VLC: 3, Title: "something else"}
	s.Player.Autoplay(prev)
	if len(ss.starts) != 0 {
		t.Fatal("autoplay over something that plays")
	}
	fake.state = tv.State{VLC: 1}
	s.Player.Autoplay(prev)
	if len(ss.starts) != 1 || fake.title != "Show S01E03" {
		t.Fatalf("starts %+v, played %q", ss.starts, fake.title)
	}
	if got := ss.starts[0]; got.Autoplay != 2 || got.Chain != 1 || got.Next != "S02E01" {
		t.Errorf("session %+v", got)
	}
	fake.state = tv.State{VLC: 3, Title: "Show S01E03", Position: 1000}
	ss.status.Length = 2_700_000
	b := get(s.mustHandler(t), "/now").Body.String()
	if !strings.Contains(b, "Next: S02E01 by itself (2 of 3)") || !strings.Contains(b, " / 45:00") {
		t.Errorf("now: %s", b)
	}
}

func (s *Server) mustHandler(t *testing.T) http.Handler {
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestStopIsAskedForTheSession(t *testing.T) {
	h, _, _, ss, _ := setupAll(t)
	post(h, "/stop", nil)
	if ss.stopAsked != 1 {
		t.Error("the session was not told")
	}
}

func TestRemoteBackFromTheID(t *testing.T) {
	h, _, _, _, _ := setupAll(t)
	if b := get(h, "/remote?id=abcdef123456").Body.String(); !strings.Contains(b, `<a class="back" href="media?id=abcdef123456">← Film</a>`) {
		t.Errorf("no back link from ?id= in\n%s", b)
	}
	if b := get(h, "/remote?id=../x").Body.String(); strings.Contains(b, `class="back"`) {
		t.Error("a back link from a bad id")
	}
}
