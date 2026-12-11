package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

const good = `{"public_url":"http://192.168.1.33:8096/","tv":"192.168.1.34:5555",
"sources":[{"name":"w","url":"https://filefin.example","token":"ffpat_x"}]}`

func TestLoadDefaults(t *testing.T) {
	c, found, err := Load(write(t, good, 0o600))
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if c.Listen != DefaultListen || c.ADB != "adb" || c.VLCComponent != DefaultVLC {
		t.Errorf("defaults: %+v", c)
	}
	if c.PublicURL != "http://192.168.1.33:8096" {
		t.Errorf("public_url not trimmed: %q", c.PublicURL)
	}
	if c.TVHost() != "192.168.1.34" {
		t.Errorf("TVHost = %q", c.TVHost())
	}
	if m := c.Missing(); len(m) != 0 {
		t.Errorf("missing %v", m)
	}
}

func TestLoadRefusesReadableByOthers(t *testing.T) {
	_, _, err := Load(write(t, good, 0o644))
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("want a mode error, got %v", err)
	}
}

func TestLoadRejectsBrokenFiles(t *testing.T) {
	for name, body := range map[string]string{
		"bad json":      `{"public_url":`,
		"unknown field": `{"public_url":"http://h:1","tv":"h:5555","sources":[{"url":"http://f","token":"t"}],"x":1}`,
		"path in url":   `{"public_url":"http://h:1/tv","tv":"h:5555","sources":[{"url":"http://f","token":"t"}]}`,
		"tv no port":    `{"public_url":"http://h:1","tv":"h","sources":[{"url":"http://f","token":"t"}]}`,
		"bad source":    `{"public_url":"http://h:1","tv":"h:5555","sources":[{"url":"ftp://f","token":"t"}]}`,
		"bad vlc":       `{"vlc_component":"just-a-package"}`,
	} {
		if _, _, err := Load(write(t, body, 0o600)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMissingFileIsTheDefaults(t *testing.T) {
	c, found, err := Load(filepath.Join(t.TempDir(), "nope", "config.json"))
	if err != nil || found {
		t.Fatal(found, err)
	}
	if c.Listen != DefaultListen || c.ADB != "adb" || c.VLCComponent != DefaultVLC || c.DryRun {
		t.Errorf("defaults: %+v", c)
	}
	want := []string{"public_url", "tv", "source_url", "source_token"}
	if m := c.Missing(); !slices.Equal(m, want) {
		t.Errorf("missing %v, want %v", m, want)
	}
}

func TestIncompleteFileLoads(t *testing.T) {
	c, found, err := Load(write(t, `{"tv":"h:5555","sources":[{"url":"http://f"}]}`, 0o600))
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if m := c.Missing(); !slices.Equal(m, []string{"public_url", "source_token"}) {
		t.Errorf("missing %v", m)
	}
	if c.Source().Name != DefaultSourceName {
		t.Errorf("source name %q", c.Source().Name)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	c, _, _ := Load(p)
	c.PublicURL = "http://10.0.0.2:8096/"
	c.TV = "10.0.0.3:5555"
	c.DryRun = true
	c.SetSource(Source{URL: "https://ff.example/", Token: "ffpat_y"})
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", fi.Mode(), err)
	}
	if di, _ := os.Stat(filepath.Dir(p)); di.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %v", di.Mode())
	}
	got, found, err := Load(p)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	want := Config{Listen: DefaultListen, PublicURL: "http://10.0.0.2:8096", TV: "10.0.0.3:5555", ADB: "adb",
		VLCComponent: DefaultVLC, DryRun: true, Sources: []Source{{Name: DefaultSourceName, URL: "https://ff.example", Token: "ffpat_y"}}}
	if got.Listen != want.Listen || got.PublicURL != want.PublicURL || got.TV != want.TV || got.ADB != want.ADB ||
		got.VLCComponent != want.VLCComponent || got.DryRun != want.DryRun || !slices.Equal(got.Sources, want.Sources) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("leftovers in the folder: %v", entries)
	}
}

func TestSaveKeepsFurtherSources(t *testing.T) {
	c := &Config{Sources: []Source{{URL: "http://a", Token: "1"}, {Name: "second", URL: "http://b", Token: "2"}}}
	c.SetSource(Source{Name: "x", URL: "http://c", Token: "3"})
	if len(c.Sources) != 2 || c.Sources[1].Name != "second" || c.Sources[0].URL != "http://c" {
		t.Errorf("%+v", c.Sources)
	}
}

func TestSaveRefusesInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	c := &Config{TV: "no-port"}
	if err := c.Save(p); err == nil {
		t.Fatal("saved")
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("a file was written")
	}
}

func TestCloneIsDeep(t *testing.T) {
	c := &Config{Sources: []Source{{URL: "http://a"}}}
	n := c.Clone()
	n.Sources[0].URL = "http://b"
	if c.Sources[0].URL != "http://a" {
		t.Error("shared sources")
	}
}

func TestChannels(t *testing.T) {
	p := write(t, `{"channels":[{"title":" Das Erste ","url":"https://de.example/master.m3u8"}]}`, 0o600)
	c, _, err := Load(p)
	if err != nil || len(c.Channels) != 1 || c.Channels[0].Title != "Das Erste" {
		t.Fatalf("%+v %v", c, err)
	}
	for name, body := range map[string]string{
		"no title":   `{"channels":[{"url":"https://x/y.m3u8"}]}`,
		"bad scheme": `{"channels":[{"title":"x","url":"rtsp://x/y"}]}`,
	} {
		if _, _, err := Load(write(t, body, 0o600)); err == nil || !strings.Contains(err.Error(), "channels[0]") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a config without channels is written without the key, as before
	q := filepath.Join(t.TempDir(), "c.json")
	if err := (&Config{}).Save(q); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(q); strings.Contains(string(b), "channels") {
		t.Error("an empty channels key was written")
	}
	n := c.Clone()
	n.Channels[0].Title = "x"
	if c.Channels[0].Title != "Das Erste" {
		t.Error("Clone shares channels")
	}
}

func TestPresets(t *testing.T) {
	p, ok := PresetByID("de-public")
	if !ok || len(p.Channels) != 14 {
		t.Fatalf("%v %d", ok, len(p.Channels))
	}
	seen := map[string]bool{}
	for _, c := range p.Channels {
		if seen[c.URL] || c.Title == "" {
			t.Errorf("duplicate or untitled: %+v", c)
		}
		seen[c.URL] = true
	}
	// valid as settings
	pc := &Config{Channels: p.Channels}
	pc.Tidy()
	if errs := pc.Check(); len(errs) != 0 {
		t.Errorf("preset not valid: %v", errs)
	}
	// by URL, not title: a renamed one counts, a same-named other stream does not
	have := []Channel{{"Erstes", " " + strings.ToUpper(p.Channels[0].URL[:8]) + p.Channels[0].URL[8:]}, {"ZDF", "https://example.org/zdf.m3u8"}}
	m := p.Missing(have)
	if len(m) != 13 || m[0].Title != "ZDF" {
		t.Errorf("missing %d, first %+v", len(m), m[0])
	}
	if len(p.Missing(p.Channels)) != 0 {
		t.Error("all present still missing some")
	}
}

func TestYouTube(t *testing.T) {
	c, _, err := Load(write(t, good, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if c.YTDLP != "" || c.YouTubeHeight() != 1080 {
		t.Errorf("default: %q %d", c.YTDLP, c.YouTubeHeight())
	}
	c.YTDLP, c.YouTubeMax = " /usr/bin/yt-dlp ", 720
	p := filepath.Join(t.TempDir(), "c.json")
	if err := c.Save(p); err != nil {
		t.Fatal(err)
	}
	back, _, err := Load(p)
	if err != nil || back.YTDLP != "/usr/bin/yt-dlp" || back.YouTubeHeight() != 720 {
		t.Fatalf("%+v %v", back, err)
	}
	back.YouTubeMax = 1080
	back.Tidy()
	if back.YouTubeMax != 0 || back.YouTubeHeight() != 1080 {
		t.Errorf("1080 is the default and not written: %d", back.YouTubeMax)
	}
	back.YouTubeMax, back.YTDLP = 2160, "a\nb"
	if errs := back.Check(); errs["youtube_max"] == "" || errs["ytdlp"] == "" {
		t.Errorf("checks: %v", errs)
	}
	off, _, _ := Load(write(t, good, 0o600))
	q := filepath.Join(t.TempDir(), "off.json")
	if err := off.Save(q); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(q); strings.Contains(string(b), "ytdlp") || strings.Contains(string(b), "youtube_max") {
		t.Errorf("YouTube keys written for a config without them:\n%s", b)
	}
}
