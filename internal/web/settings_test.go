package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/session"
)

type settingsRig struct {
	h       http.Handler
	s       *Server
	tv      *fakeTV
	tk      *fakeTickets
	ss      *fakeSessions
	path    string
	applied []*config.Config
	tokens  []string // tokens VerifyFileFin was given
}

// rig is a server with the settings c (nil: a first start without a file).
func rig(t *testing.T, c *config.Config) *settingsRig {
	t.Helper()
	_, _, _, _, s := setupAll(t)
	r := &settingsRig{s: s, tv: s.TV.(*fakeTV), tk: s.Player.Tickets.(*fakeTickets), ss: s.Sessions.(*fakeSessions),
		path: filepath.Join(t.TempDir(), "tvcast", "config.json")}
	if c == nil {
		c, _, _ = config.Load(r.path)
	}
	s.Path = r.path
	s.SetConfig(c)
	s.Apply = func(c *config.Config) { r.applied = append(r.applied, c) }
	s.VerifyFileFin = func(_ context.Context, base, token string) error {
		r.tokens = append(r.tokens, token)
		if token == "good" || token == "ffpat_stored" {
			return nil
		}
		return fmt.Errorf("FileFin /api/categories: 401: the token was refused (revoked?)")
	}
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	return r
}

func complete() *config.Config {
	c := &config.Config{PublicURL: "http://127.0.0.1:1", TV: "10.0.0.3:5555",
		Sources: []config.Source{{Name: "home", URL: "https://ff.example", Token: "ffpat_stored"}}}
	c.Tidy()
	return c
}

func allFields() url.Values {
	return url.Values{"box": {"all"}, "public_url": {"http://10.0.0.2:8096"}, "tv": {"10.0.0.3:5555"},
		"adb": {"adb"}, "vlc_component": {config.DefaultVLC}, "source_url": {"https://ff.example"},
		"source_token": {"good"}, "source_name": {""}}
}

func TestFirstStartShowsOnlySettings(t *testing.T) {
	r := rig(t, nil)
	if w := get(r.h, "/"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "settings" {
		t.Fatalf("/: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := get(r.h, "/browse"); w.Code != http.StatusSeeOther {
		t.Errorf("/browse: %d", w.Code)
	}
	if w := get(r.h, "/s/abc/api/media/x/file/0"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("/s/: %d", w.Code)
	}
	if w := get(r.h, "/healthz"); w.Code != 200 {
		t.Errorf("/healthz: %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req.Host = "192.168.1.10:8096"
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	body := w.Body.String()
	for _, want := range []string{"Save and start", "Still needed: Address of tvcast for the TV, TV address, FileFin URL, FileFin token",
		`value="http://192.168.1.10:8096"`, "How to switch ADB on", `value="adb"`} {
		if !strings.Contains(body, want) {
			t.Errorf("first start page lacks %q", want)
		}
	}
	for _, not := range []string{`class="strip"`, `action="search"`, `href="browse"`, "<h2>Status</h2>"} {
		if strings.Contains(body, not) {
			t.Errorf("first start page has %q", not)
		}
	}
	if len(r.tv.verified) != 0 {
		t.Error("the TV was verified on a first start")
	}
}

func TestFirstSaveSetsUp(t *testing.T) {
	r := rig(t, nil)
	w := post(r.h, "/settings", allFields())
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "settings?saved=all" {
		t.Fatalf("%d %q\n%s", w.Code, w.Header().Get("Location"), w.Body)
	}
	fi, err := os.Stat(r.path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", fi, err)
	}
	c, found, err := config.Load(r.path)
	if err != nil || !found || c.TV != "10.0.0.3:5555" || c.Source().Token != "good" || c.Source().Name != config.DefaultSourceName {
		t.Fatalf("saved %+v %v", c, err)
	}
	if len(r.applied) != 1 || r.applied[0].PublicURL != "http://10.0.0.2:8096" {
		t.Errorf("applied %v", r.applied)
	}
	if w := get(r.h, "/"); w.Code != 200 {
		t.Errorf("home after the first save: %d", w.Code)
	}
	if func() string { u, _ := r.s.Player.Settings(); return u }() != "http://10.0.0.2:8096" {
		t.Errorf("public url %q", func() string { u, _ := r.s.Player.Settings(); return u }())
	}
}

func TestSaveRefusesBadOrMissingValues(t *testing.T) {
	r := rig(t, nil)
	f := allFields()
	f.Set("tv", "no-port")
	f.Set("source_token", "")
	w := post(r.h, "/settings", f)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "want host:port") || !strings.Contains(w.Body.String(), "Needed.") {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	if _, err := os.Stat(r.path); err == nil {
		t.Error("a file was written")
	}
	// the form keeps what was typed
	if !strings.Contains(w.Body.String(), `value="no-port"`) {
		t.Error("typed value lost")
	}
	// a complete config may not lose a needed value either
	r2 := rig(t, complete())
	w = post(r2.h, "/settings", url.Values{"box": {"tv"}, "tv": {""}, "public_url": {"http://10.0.0.2:8096"}, "adb": {"adb"}, "vlc_component": {config.DefaultVLC}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("empty TV saved: %d", w.Code)
	}
}

func TestTokenNeverSentAndKept(t *testing.T) {
	r := rig(t, complete())
	w := get(r.h, "/settings")
	if strings.Contains(w.Body.String(), "ffpat_stored") {
		t.Fatal("the stored token is in the page")
	}
	if !strings.Contains(w.Body.String(), "stored: leave empty to keep it") {
		t.Error("no hint that a token is stored")
	}
	w = post(r.h, "/settings", url.Values{"box": {"filefin"}, "source_url": {"https://ff.example/"}, "source_token": {""}, "source_name": {"renamed"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	c, _, _ := config.Load(r.path)
	if c.Source().Token != "ffpat_stored" || c.Source().Name != "renamed" || c.TV != "10.0.0.3:5555" {
		t.Errorf("saved %+v", c)
	}
}

func TestNewURLNeedsTheTokenAgain(t *testing.T) {
	r := rig(t, complete())
	w := post(r.h, "/settings", url.Values{"box": {"filefin"}, "source_url": {"https://evil.example"}, "source_token": {""}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "needs the token again") {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	w = post(r.h, "/verify", url.Values{"box": {"filefin"}, "verify": {"filefin"}, "source_url": {"https://evil.example"}, "source_token": {""}})
	if len(r.tokens) != 0 || !strings.Contains(w.Body.String(), "needs the token again") {
		t.Errorf("verify sent %v", r.tokens)
	}
}

func TestVerifyUsesTheForm(t *testing.T) {
	r := rig(t, complete())
	w := post(r.h, "/verify", url.Values{"box": {"tv"}, "verify": {"tv"}, "tv": {"10.9.9.9:5555"}, "adb": {"/opt/adb"},
		"vlc_component": {config.DefaultVLC}, "public_url": {"http://10.0.0.2:8096"}, "dry_run": {"1"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "fake TV answers at 10.9.9.9:5555") || !strings.Contains(w.Body.String(), `value="10.9.9.9:5555"`) {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	if v := r.tv.verified[0]; v.ADB != "/opt/adb" || !v.DryRun {
		t.Errorf("verified %+v", v)
	}
	if _, err := os.Stat(r.path); err == nil || len(r.applied) != 0 {
		t.Error("verify saved something")
	}
	// FileFin: the stored token for the stored URL when the field is empty, the typed one otherwise
	post(r.h, "/verify", url.Values{"box": {"filefin"}, "verify": {"filefin"}, "source_url": {"https://ff.example"}, "source_token": {""}})
	w = post(r.h, "/verify", url.Values{"box": {"filefin"}, "verify": {"filefin"}, "source_url": {"https://ff.example"}, "source_token": {"typed"}})
	if strings.Join(r.tokens, ",") != "ffpat_stored,typed" || !strings.Contains(w.Body.String(), "401") {
		t.Errorf("tokens %v\n%s", r.tokens, w.Body)
	}
	if !strings.Contains(w.Body.String(), `value="typed"`) {
		t.Error("the typed token is not given back to the form")
	}
}

func TestStatusChecksTheSavedSettings(t *testing.T) {
	self := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "tvcast 9.9") }))
	defer self.Close()
	c := complete()
	c.PublicURL = self.URL
	r := rig(t, c)
	body := get(r.h, "/settings").Body.String()
	for _, want := range []string{"<h2>Status</h2>", "https://ff.example answers and takes the token", "is tvcast (9.9)", "fake TV answers at 10.0.0.3:5555"} {
		if !strings.Contains(body, want) {
			t.Errorf("status lacks %q", want)
		}
	}
}

func TestSaveThatStopsThePlayAsksFirst(t *testing.T) {
	r := rig(t, complete())
	r.ss.status = session.Status{Session: session.Session{Media: "abcdef123456"}, Running: true}
	f := url.Values{"box": {"tv"}, "tv": {"10.0.0.4:5555"}, "public_url": {"http://10.0.0.2:8096"}, "adb": {"adb"}, "vlc_component": {config.DefaultVLC}}
	w := post(r.h, "/settings", f)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Save and stop the play") || r.tv.stopped || len(r.applied) != 0 {
		t.Fatalf("%d stopped=%v\n%s", w.Code, r.tv.stopped, w.Body)
	}
	f.Set("confirm", "1")
	if w := post(r.h, "/settings", f); w.Code != http.StatusSeeOther {
		t.Fatalf("%d", w.Code)
	}
	if !r.tv.stopped || r.tk.revoked == 0 || r.ss.stopAsked != 1 || len(r.applied) != 1 {
		t.Errorf("stopped=%v revoked=%d stopAsked=%d applied=%d", r.tv.stopped, r.tk.revoked, r.ss.stopAsked, len(r.applied))
	}
	// dry run only: the play goes on, no question
	r.tv.stopped = false
	f = url.Values{"box": {"tv"}, "tv": {"10.0.0.4:5555"}, "public_url": {"http://10.0.0.2:8096"}, "adb": {"adb"}, "vlc_component": {config.DefaultVLC}, "dry_run": {"1"}}
	if w := post(r.h, "/settings", f); w.Code != http.StatusSeeOther || r.tv.stopped {
		t.Errorf("%d stopped=%v", w.Code, r.tv.stopped)
	}
	if _, dry := r.s.Player.Settings(); !dry {
		t.Error("dry run not applied to the server")
	}
}

func TestSettingsRefuseCrossOrigin(t *testing.T) {
	r := rig(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(allFields().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("%d", w.Code)
	}
	if _, err := os.Stat(r.path); err == nil {
		t.Error("saved")
	}
}

func TestSubtitleReadingSetting(t *testing.T) {
	r := rig(t, complete())
	if body := get(r.h, "/settings").Body.String(); !strings.Contains(body, `name="lengthen" value="1" checked`) {
		t.Fatalf("lengthening is not on by default:\n%s", body)
	}
	if w := post(r.h, "/settings", url.Values{"box": {"subtitles"}}); w.Code != http.StatusSeeOther || !r.s.Player.KeepCueTimes() {
		t.Fatalf("off: %d, keep=%v", w.Code, r.s.Player.KeepCueTimes())
	}
	if saved, _, err := config.Load(r.path); err != nil || !saved.KeepCueTimes || saved.Source().Token != "ffpat_stored" {
		t.Errorf("saved %+v %v", saved, err)
	}
	if w := post(r.h, "/settings", url.Values{"box": {"subtitles"}, "lengthen": {"1"}}); w.Code != http.StatusSeeOther || r.s.Player.KeepCueTimes() {
		t.Fatalf("on again: %d, keep=%v", w.Code, r.s.Player.KeepCueTimes())
	}
	if saved, _, _ := config.Load(r.path); saved.KeepCueTimes {
		t.Error("on is the default and is not written")
	}
}
