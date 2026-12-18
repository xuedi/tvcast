package web

// The settings page. tvcast is a LAN tool without a login: whoever reaches the page may change the settings, and the cross-origin
// protection on every POST is what stops another website from doing it through a browser. The
// FileFin token is never sent to a browser: the field is empty and means "keep the stored one",
// and a new FileFin URL needs the token typed again, so the stored token never goes to another
// server.
//
// Each box is its own form and saves only its fields; a first start (no file, or one missing
// what tvcast needs) shows one form with every box and one Save, and every other page leads
// here until that save. A save is checked, written to the file, and only then handed to the
// running parts (Apply): no restart. A save that changes the TV or the FileFin server while a
// play runs asks first, and stops the play. Verify tries the values in the form, saved or not.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xuedi/tvcast/internal/check"
	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/tv"
	"github.com/xuedi/tvcast/internal/youtube"
)

// SetConfig makes c the settings the page shows and the server plays with.
func (s *Server) SetConfig(c *config.Config) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.cfg = c.Clone()
	if s.Player != nil {
		s.Player.Set(c.PublicURL, c.DryRun)
		s.Player.SetKeepCueTimes(c.KeepCueTimes)
	}
}

// config is a copy of the current settings; nil without SetConfig.
func (s *Server) config() *config.Config {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if s.cfg == nil {
		return nil
	}
	return s.cfg.Clone()
}

// incomplete: tvcast is not set up yet, only Settings works.
func (s *Server) incomplete() bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg != nil && len(s.cfg.Missing()) > 0
}

// gate leads every page to Settings while tvcast is not set up. /healthz and the stylesheet
// keep working; the relay has nothing to serve yet.
func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case !s.incomplete(), p == "/settings", p == "/verify", p == "/healthz", p == "/api/youtube", strings.HasPrefix(p, "/static/"):
			next.ServeHTTP(w, r)
		case strings.HasPrefix(p, "/s/"):
			http.Error(w, "tvcast is not set up yet", http.StatusServiceUnavailable)
		default:
			redirect(w, "settings")
		}
	})
}

// labels name the fields on the page, for "missing" and the log.
var labels = map[string]string{
	"public_url":    "Address of tvcast for the TV",
	"tv":            "TV address",
	"adb":           "adb program",
	"vlc_component": "VLC's player",
	"source_name":   "FileFin name",
	"source_url":    "FileFin URL",
	"source_token":  "FileFin token",
	"ytdlp":         "yt-dlp program",
	"youtube_max":   "Highest quality",
}

type settingsView struct {
	First     bool              // not set up: one form, one Save
	Missing   []string          // labels of what is still needed
	Form      settingsForm      // the values in the fields
	Errs      map[string]string // by field
	Status    []check.Check     // the saved settings, checked when the page opens
	Verified  map[string][]check.Check
	Confirm   string           // the box whose save would stop the play: asked first
	Chans     []config.Channel // the Live channels box: the channels and one empty row to add one
	Presets   []presetOffer    // presets with channels not in the settings yet
	TokenSet  bool             // a token is stored
	Qualities []int            // the YouTube box's choices
	Listen    string
	Path      string
	Version   string
}

// presetOffer is a preset's button: how many of its channels it would add.
type presetOffer struct {
	ID, Name string
	Missing  int
	All      bool // none of them is there yet
}

// settingsForm is what the fields show. Token is only ever what the browser just sent (a Verify
// or a refused save gives it back); the stored token is never in it.
type settingsForm struct {
	PublicURL, TV, ADB, VLC string
	DryRun                  bool
	SourceName, SourceURL   string
	Token                   string
	YTDLP                   string
	YouTubeMax              int
	Lengthen                bool // short subtitles get more time to read
}

func formOf(c *config.Config) settingsForm {
	src := c.Source()
	return settingsForm{PublicURL: c.PublicURL, TV: c.TV, ADB: c.ADB, VLC: c.VLCComponent, DryRun: c.DryRun,
		SourceName: src.Name, SourceURL: src.URL, YTDLP: c.YTDLP, YouTubeMax: c.YouTubeHeight(),
		Lengthen: !c.KeepCueTimes}
}

// boxes: which fields each form carries.
var boxes = map[string][]string{
	"tv":        {"public_url", "tv", "adb", "vlc_component", "dry_run"},
	"filefin":   {"source_name", "source_url", "source_token"},
	"all":       {"public_url", "tv", "adb", "vlc_component", "dry_run", "source_name", "source_url", "source_token"},
	"channels":  {"channels"},
	"youtube":   {"ytdlp", "youtube_max"},
	"subtitles": {"lengthen"},
}

// fromForm puts the posted fields of box onto c (a copy of old) and returns the form as sent
// and the errors only the page can see (the token rule).
func fromForm(c, old *config.Config, r *http.Request, box string) (settingsForm, map[string]string) {
	errs := map[string]string{}
	if box == "channels" {
		if chs, ok := channelsFrom(r); ok {
			if p, ok := config.PresetByID(r.PostFormValue("preset")); ok {
				chs = append(chs, p.Missing(chs)...) // only what is not there yet, by URL
			}
			c.Channels = chs
		} else {
			errs["channels"] = "The form came back broken; reload the page."
		}
	}
	f := formOf(c)
	v := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	if slices.Contains(boxes[box], "tv") {
		f.PublicURL, f.TV, f.ADB, f.VLC, f.DryRun = v("public_url"), v("tv"), v("adb"), v("vlc_component"), r.PostFormValue("dry_run") == "1"
		c.PublicURL, c.TV, c.ADB, c.VLCComponent, c.DryRun = f.PublicURL, f.TV, f.ADB, f.VLC, f.DryRun
	}
	if slices.Contains(boxes[box], "lengthen") {
		f.Lengthen = r.PostFormValue("lengthen") == "1"
		c.KeepCueTimes = !f.Lengthen
	}
	if slices.Contains(boxes[box], "ytdlp") {
		f.YTDLP = v("ytdlp")
		f.YouTubeMax, _ = strconv.Atoi(v("youtube_max"))
		c.YTDLP, c.YouTubeMax = f.YTDLP, f.YouTubeMax
	}
	if slices.Contains(boxes[box], "source_url") {
		f.SourceName, f.SourceURL, f.Token = v("source_name"), v("source_url"), v("source_token")
		src := old.Source()
		oldURL := strings.TrimSuffix(src.URL, "/")
		src.Name, src.URL = f.SourceName, strings.TrimSuffix(f.SourceURL, "/")
		switch {
		case f.Token != "":
			src.Token = f.Token
		case src.URL != oldURL && src.URL != "" && oldURL != "":
			src.Token = ""
			errs["source_token"] = "A new FileFin URL needs the token again, so the stored one never goes to another server."
		}
		c.SetSource(src)
	}
	c.Tidy()
	return f, errs
}

func (s *Server) settingsPage(c *config.Config, f settingsForm) view {
	v := view{Title: "Settings", Set: &settingsView{Form: f, TokenSet: c.Source().Token != "", Listen: c.Listen,
		Path: s.Path, Version: s.Version, Errs: map[string]string{}, Verified: map[string][]check.Check{},
		Chans: append(c.Clone().Channels, config.Channel{}), Qualities: config.YouTubeQualities}}
	for _, k := range c.Missing() {
		v.Set.Missing = append(v.Set.Missing, labels[k])
	}
	v.Set.First = len(v.Set.Missing) > 0
	for _, p := range config.Presets {
		if n := len(p.Missing(c.Channels)); n > 0 {
			v.Set.Presets = append(v.Set.Presets, presetOffer{ID: p.ID, Name: p.Name, Missing: n, All: n == len(p.Channels)})
		}
	}
	return v
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	if c == nil {
		http.NotFound(w, r)
		return
	}
	f := formOf(c)
	v := s.settingsPage(c, f)
	if v.Set.First {
		if f.PublicURL == "" {
			v.Set.Form.PublicURL = guessPublic(r)
		}
	} else {
		v.Set.Status = s.status(r.Context(), c)
	}
	switch r.URL.Query().Get("saved") {
	case "all":
		v.Notice = "Saved: tvcast is set up. The status below says whether FileFin and the TV answer."
	case "tv", "filefin", "channels", "youtube":
		v.Notice = "Saved."
	}
	s.render(w, "settings", http.StatusOK, v)
}

// guessPublic is the address the browser used, as a first guess of how the TV reaches tvcast;
// "" when that is this machine's loopback.
func guessPublic(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = r.Host
	}
	if ip := net.ParseIP(h); h == "" || h == "localhost" || (ip != nil && ip.IsLoopback()) {
		return ""
	}
	return "http://" + r.Host
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	old := s.config()
	box := r.PostFormValue("box")
	if old == nil || boxes[box] == nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	c := old.Clone()
	f, errs := fromForm(c, old, r, box)
	for k, e := range c.Check() {
		errs[k] = e
	}
	for _, k := range c.Missing() {
		if _, ok := errs[k]; !ok {
			errs[k] = "Needed."
		}
	}
	v := s.settingsPage(old, f)
	if box == "channels" {
		v.Set.Chans = append(c.Clone().Channels, config.Channel{}) // as sent, in their new order
	}
	if len(errs) > 0 {
		v.Set.Errs = errs
		v.Error = "Not saved: see the fields marked below."
		s.render(w, "settings", http.StatusBadRequest, v)
		return
	}
	ss, ok := s.Sessions.Status()
	stops := ok && ss.Running && (c.TV != old.TV || c.Source().URL != old.Source().URL)
	if stops && r.PostFormValue("confirm") != "1" {
		v.Set.Confirm = box
		s.render(w, "settings", http.StatusOK, v)
		return
	}
	if stops {
		s.Log.Info("web: settings change the TV or FileFin, stopping the play first")
		if err := s.Player.Stop(r.Context()); err != nil {
			s.Log.Warn("web: stopping the play failed", "err", err)
		}
	}
	if err := c.Save(s.Path); err != nil {
		s.Log.Error("web: settings not saved", "path", s.Path, "err", err)
		v.Error = "Not saved: " + err.Error()
		s.render(w, "settings", http.StatusInternalServerError, v)
		return
	}
	s.Log.Info("web: settings saved", "box", box, "path", s.Path, "changed", strings.Join(changed(old, c), ","))
	s.SetConfig(c)
	if s.Apply != nil {
		s.Apply(c)
	}
	redirect(w, "settings?saved="+box)
}

// changed names the fields that differ, for the log (a token only as "source_token").
func changed(a, b *config.Config) []string {
	var out []string
	add := func(k string, diff bool) {
		if diff {
			out = append(out, k)
		}
	}
	sa, sb := a.Source(), b.Source()
	add("public_url", a.PublicURL != b.PublicURL)
	add("tv", a.TV != b.TV)
	add("adb", a.ADB != b.ADB)
	add("vlc_component", a.VLCComponent != b.VLCComponent)
	add("dry_run", a.DryRun != b.DryRun)
	add("source_name", sa.Name != sb.Name)
	add("source_url", sa.URL != sb.URL)
	add("source_token", sa.Token != sb.Token)
	add("channels", !slices.Equal(a.Channels, b.Channels))
	add("ytdlp", a.YTDLP != b.YTDLP)
	add("youtube_max", a.YouTubeHeight() != b.YouTubeHeight())
	add("keep_cue_times", a.KeepCueTimes != b.KeepCueTimes)
	return out
}

// verify tries one part of the posted form (verify=tv, public_url or filefin) and shows the page
// again with the form as it was sent and the answer next to the box.
func (s *Server) verify(w http.ResponseWriter, r *http.Request) {
	old := s.config()
	box, what := r.PostFormValue("box"), r.PostFormValue("verify")
	if old == nil || boxes[box] == nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	c := old.Clone()
	f, errs := fromForm(c, old, r, box)
	var res []check.Check
	switch what {
	case "tv":
		if c.TV == "" {
			res = []check.Check{{Name: "TV", Result: check.Fail, Text: "No TV address yet."}}
			break
		}
		s.Log.Info("web: verify asked", "what", "tv", "tv", c.TV)
		res = s.TV.Verify(r.Context(), tv.Conf{ADB: c.ADB, Addr: c.TV, Component: c.VLCComponent, DryRun: c.DryRun})
	case "public_url":
		res = []check.Check{checkPublic(r.Context(), c.PublicURL)}
	case "youtube":
		if msg, ok := errs["youtube_max"]; ok {
			res = []check.Check{{Name: "YouTube", Result: check.Fail, Text: msg}}
			break
		}
		s.Log.Info("web: verify asked", "what", "youtube", "ytdlp", c.YTDLP)
		res = []check.Check{s.checkYouTube(r.Context(), c.YTDLP, c.YouTubeHeight())}
	case "filefin":
		if msg, ok := errs["source_token"]; ok {
			res = []check.Check{{Name: "FileFin", Result: check.Fail, Text: msg}}
			break
		}
		src := c.Source()
		res = []check.Check{s.checkFileFin(r.Context(), src.URL, src.Token)}
	default:
		rows := postedRows(r)
		n, ok := strings.CutPrefix(what, "channel:")
		i, err := strconv.Atoi(n)
		if !ok || err != nil || i < 0 || i >= len(rows) {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		res = []check.Check{s.checkChannel(r.Context(), rows[i])}
	}
	v := s.settingsPage(old, f)
	if box == "channels" {
		v.Set.Chans = postedRows(r) // as sent, so the answer sits next to its row
		if n := len(v.Set.Chans); n == 0 || v.Set.Chans[n-1] != (config.Channel{}) {
			v.Set.Chans = append(v.Set.Chans, config.Channel{})
		}
	}
	v.Set.Errs = errs
	v.Set.Verified[what] = res
	s.render(w, "settings", http.StatusOK, v)
}

// status checks the saved settings, the three in parallel: the TV may take a while not to answer.
func (s *Server) status(ctx context.Context, c *config.Config) []check.Check {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var ff, pub, yt check.Check
	var tvc []check.Check
	var wg sync.WaitGroup
	wg.Go(func() { src := c.Source(); ff = s.checkFileFin(ctx, src.URL, src.Token) })
	wg.Go(func() { pub = checkPublic(ctx, c.PublicURL) })
	wg.Go(func() {
		tvc = s.TV.Verify(ctx, tv.Conf{ADB: c.ADB, Addr: c.TV, Component: c.VLCComponent, DryRun: c.DryRun})
	})
	if c.YTDLP != "" { // only the version: resolving a video takes seconds, Verify does that
		wg.Go(func() {
			yt = check.Check{Name: "YouTube", Result: check.Pass}
			if ver, err := youtube.Version(ctx, s.runner(), c.YTDLP); err != nil {
				yt.Result, yt.Text = check.Fail, err.Error()
			} else {
				yt.Text = "yt-dlp " + ver + " is there. Verify YouTube below tries a video."
			}
		})
	}
	wg.Wait()
	out := append([]check.Check{ff, pub}, tvc...)
	if c.YTDLP != "" {
		out = append(out, yt)
	}
	return out
}

func (s *Server) checkFileFin(ctx context.Context, base, token string) check.Check {
	if token == "" {
		return check.Check{Name: "FileFin", Result: check.Fail, Text: "No token yet: make one in FileFin (a personal access token) and paste it."}
	}
	verify := s.VerifyFileFin
	if verify == nil {
		verify = filefin.Verify
	}
	if err := verify(ctx, base, token); err != nil {
		return check.Check{Name: "FileFin", Result: check.Fail, Text: err.Error()}
	}
	return check.Check{Name: "FileFin", Result: check.Pass, Text: base + " answers and takes the token."}
}

// checkPublic asks tvcast's /healthz at pub: is that address this tvcast? Whether the TV can
// reach it shows only with a play.
func checkPublic(ctx context.Context, pub string) check.Check {
	name := "Address for the TV"
	if pub == "" {
		return check.Check{Name: name, Result: check.Fail, Text: "Not set."}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pub+"/healthz", nil)
	if err != nil {
		return check.Check{Name: name, Result: check.Fail, Text: err.Error()}
	}
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			err = errors.New("no answer in time")
		}
		return check.Check{Name: name, Result: check.Fail, Text: "Nothing answers at " + pub + " (" + err.Error() + "). Use this machine's LAN address and tvcast's port."}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	if body := strings.TrimSpace(string(b)); resp.StatusCode == http.StatusOK && strings.HasPrefix(body, "tvcast ") {
		return check.Check{Name: name, Result: check.Pass, Text: pub + " is tvcast (" + strings.TrimPrefix(body, "tvcast ") + "). The TV has to reach it too: the first play shows that."}
	}
	return check.Check{Name: name, Result: check.Fail, Text: pub + " answers, but it is not tvcast."}
}
