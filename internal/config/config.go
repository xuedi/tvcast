// Package config reads and writes tvcast's config file, ~/.config/tvcast/config.json. It holds
// the FileFin token, so it must be readable by its owner only (0600); Load refuses it otherwise,
// and Save writes it so.
//
// The file may be missing or incomplete: tvcast then
// starts with the defaults and its page shows only Settings until a save completes it (Missing).
// A broken file (bad JSON, an unknown key, a value that does not parse, readable by others) still
// refuses to start, so a typo is never overwritten by an empty form.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultVLC is the activity tvcast starts on the TV (VLC for Android 3.x).
const DefaultVLC = "org.videolan.vlc/.gui.video.VideoPlayerActivity"

// DefaultListen is where tvcast listens without a listen key: every address, so a fresh install
// on a box without a screen can be set up from another machine on the LAN.
const DefaultListen = ":8096"

// DefaultSourceName names the source when the page leaves the name empty.
const DefaultSourceName = "FileFin"

// Source is one FileFin server. Only the first one is used so far.
type Source struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Channel is a live channel: a title and the URL of its stream (HLS, or a plain MP4/TS stream),
// played through the relay.
type Channel struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Config is the file. The key order here is the order Save writes.
type Config struct {
	// Listen is the address of the page and the relay, e.g. :8096 or 127.0.0.1:8096.
	Listen string `json:"listen"`
	// PublicURL is how the TV reaches this tvcast, e.g. http://192.168.1.33:8096, no path.
	PublicURL string `json:"public_url"`
	// TV is the TV's ADB address, host:port.
	TV string `json:"tv"`
	// ADB is the adb binary; "adb" from PATH by default.
	ADB          string `json:"adb"`
	VLCComponent string `json:"vlc_component"`
	// DryRun logs the ADB commands instead of running them: the page works, the TV is left alone.
	DryRun   bool      `json:"dry_run"`
	Sources  []Source  `json:"sources"`
	Channels []Channel `json:"channels,omitempty"`
	// YTDLP is the yt-dlp program that finds YouTube videos' streams; "" = YouTube off.
	YTDLP string `json:"ytdlp,omitempty"`
	// YouTubeMax is the highest YouTube quality, 480, 720 or 1080 (0 = 1080).
	YouTubeMax int `json:"youtube_max,omitempty"`
	// KeepCueTimes passes subtitles with their own cue times; by default short cues get more time
	// to read, as far as the next cue allows.
	KeepCueTimes bool `json:"keep_cue_times,omitempty"`
}

// YouTubeQualities are the values YouTubeMax may have.
var YouTubeQualities = []int{1080, 720, 480}

// YouTubeHeight is the highest YouTube quality in use.
func (c *Config) YouTubeHeight() int {
	if c.YouTubeMax == 0 {
		return YouTubeQualities[0]
	}
	return c.YouTubeMax
}

// DefaultPath is $XDG_CONFIG_HOME/tvcast/config.json, ~/.config/tvcast/config.json without it.
func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "tvcast", "config.json")
}

// Load reads path. A missing file is not an error: the result is the defaults and found is
// false. Missing keys are filled with defaults where there is one; what has none shows in
// Missing.
func Load(path string) (c *Config, found bool, err error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		c = &Config{}
		c.Tidy()
		return c, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return nil, true, fmt.Errorf("config %s holds a token and is readable by others (mode %04o): chmod 600 it", path, perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, true, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	c = &Config{}
	if err := dec.Decode(c); err != nil {
		return nil, true, fmt.Errorf("config %s: %w", path, err)
	}
	c.Tidy()
	if errs := c.Check(); len(errs) > 0 {
		var msgs []string
		for _, k := range slices.Sorted(maps.Keys(errs)) {
			msgs = append(msgs, k+": "+errs[k])
		}
		return nil, true, fmt.Errorf("config %s: %s", path, strings.Join(msgs, "; "))
	}
	return c, true, nil
}

// Tidy fills what has a default and tidies what the page or a hand would leave untidy (spaces,
// a trailing slash, an empty source name).
func (c *Config) Tidy() {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.ADB == "" {
		c.ADB = "adb"
	}
	if c.VLCComponent == "" {
		c.VLCComponent = DefaultVLC
	}
	c.PublicURL = strings.TrimSuffix(strings.TrimSpace(c.PublicURL), "/")
	c.TV = strings.TrimSpace(c.TV)
	c.YTDLP = strings.TrimSpace(c.YTDLP)
	if c.YouTubeMax == YouTubeQualities[0] {
		c.YouTubeMax = 0 // the default is not written
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		s.URL = strings.TrimSuffix(strings.TrimSpace(s.URL), "/")
		s.Token = strings.TrimSpace(s.Token)
		if strings.TrimSpace(s.Name) == "" {
			s.Name = DefaultSourceName
		}
	}
	for i := range c.Channels {
		c.Channels[i].Title = strings.TrimSpace(c.Channels[i].Title)
		c.Channels[i].URL = strings.TrimSpace(c.Channels[i].URL)
	}
}

// Fields are the keys Check and Missing name, in the order the page shows them.
var Fields = []string{"public_url", "tv", "adb", "vlc_component", "source_name", "source_url", "source_token", "ytdlp", "youtube_max"}

// Check tells, per field, what is wrong with a value that is set. An empty value is not wrong
// here; Missing names the empty ones that are needed.
func (c *Config) Check() map[string]string {
	errs := map[string]string{}
	if c.PublicURL != "" {
		if u, err := url.Parse(c.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			errs["public_url"] = "want http://host:port, without a path"
		}
	}
	if c.TV != "" {
		if h, p, err := net.SplitHostPort(c.TV); err != nil || h == "" || p == "" {
			errs["tv"] = "want host:port, e.g. 192.168.1.50:5555"
		} else if strings.ContainsAny(c.TV, " '\"") {
			errs["tv"] = "no spaces or quotes"
		}
	}
	if strings.ContainsAny(c.ADB, "\n\r") {
		errs["adb"] = "one line"
	}
	if strings.ContainsAny(c.YTDLP, "\n\r") {
		errs["ytdlp"] = "one line"
	}
	if c.YouTubeMax != 0 && !slices.Contains(YouTubeQualities, c.YouTubeMax) {
		errs["youtube_max"] = "1080, 720 or 480"
	}
	if pkg, act, ok := strings.Cut(c.VLCComponent, "/"); !ok || pkg == "" || act == "" || strings.ContainsAny(c.VLCComponent, " '\"") {
		errs["vlc_component"] = "want package/activity, e.g. " + DefaultVLC
	}
	for i, s := range c.Sources {
		key := func(f string) string {
			if i == 0 {
				return "source_" + f
			}
			return fmt.Sprintf("sources[%d].%s", i, f)
		}
		if s.URL != "" {
			if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs[key("url")] = "want an http(s) URL, e.g. https://filefin.example.org"
			}
		}
		if strings.ContainsAny(s.Token, " \n\r") {
			errs[key("token")] = "no spaces"
		}
	}
	for i, ch := range c.Channels {
		if ch.Title == "" {
			errs[fmt.Sprintf("channels[%d].title", i)] = "a title, e.g. Das Erste"
		}
		if u, err := url.Parse(ch.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(ch.URL, " '\"") {
			errs[fmt.Sprintf("channels[%d].url", i)] = "want the stream's http(s) URL, e.g. https://…/master.m3u8"
		}
	}
	return errs
}

// Missing names the needed fields that are empty; none = tvcast can play.
func (c *Config) Missing() []string {
	var m []string
	if c.PublicURL == "" {
		m = append(m, "public_url")
	}
	if c.TV == "" {
		m = append(m, "tv")
	}
	if len(c.Sources) == 0 || c.Sources[0].URL == "" {
		m = append(m, "source_url")
	}
	if len(c.Sources) == 0 || c.Sources[0].Token == "" {
		m = append(m, "source_token")
	}
	return m
}

// Source is the source in use (the first); the zero Source when there is none.
func (c *Config) Source() Source {
	if len(c.Sources) == 0 {
		return Source{}
	}
	return c.Sources[0]
}

// SetSource replaces the source in use, keeping any further ones as they are.
func (c *Config) SetSource(s Source) {
	if len(c.Sources) == 0 {
		c.Sources = []Source{s}
		return
	}
	c.Sources[0] = s
}

// Clone is a deep copy, for a save that may be thrown away.
func (c *Config) Clone() *Config {
	n := *c
	n.Sources = append([]Source(nil), c.Sources...)
	n.Channels = append([]Channel(nil), c.Channels...)
	return &n
}

// Save writes c to path: checked first, then a temp file in the same folder (made 0700 if it
// does not exist), synced and renamed over the old one, so a crash leaves the old file or the
// new one. 0600, like the file it replaces.
func (c *Config) Save(path string) error {
	c.Tidy()
	if errs := c.Check(); len(errs) > 0 {
		return fmt.Errorf("not saved: %d field(s) not valid", len(errs))
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after the rename; cleans up after a failure
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// TVHost is the TV's address without the port: the only client the relay serves.
func (c *Config) TVHost() string {
	h, _, _ := net.SplitHostPort(c.TV)
	return h
}
