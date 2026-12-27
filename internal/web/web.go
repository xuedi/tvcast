// Package web is tvcast's page: home rows, the category tree, a media page with play buttons,
// search, posters fetched through tvcast (the browser has no token), the remote (a strip on
// every page, the remote page, now playing), the Live page and Settings. What a button does on
// the TV is internal/player's. Server-rendered; static/remote.js only sends the remote's forms
// without a reload and keeps now playing fresh, and everything works without it. Every route is
// one level deep and every link relative, so the page works the same at / and behind a reverse
// proxy's path prefix (armdash's proxy links, for one).
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"

	"github.com/xuedi/tvcast/internal/check"
	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
	"github.com/xuedi/tvcast/internal/youtube"
)

// Library is the FileFin the pages read (filefin.Client).
type Library interface {
	Home(ctx context.Context) (*filefin.Home, error)
	Categories(ctx context.Context) ([]filefin.Category, error)
	CategoryMedia(ctx context.Context, id int64) ([]filefin.MediaSummary, error)
	Search(ctx context.Context, q url.Values) ([]filefin.MediaSummary, error)
	Media(ctx context.Context, id string) (*filefin.Media, error)
	Raw(ctx context.Context, path, rawQuery string, hdr http.Header) (*http.Response, error)
}

// TV is what the remote and Settings ask of the TV directly (tv.TV); plays go through the Player.
type TV interface {
	Key(ctx context.Context, name string) error
	SetVolume(ctx context.Context, n int) error
	State(ctx context.Context) (tv.State, error)
	Verify(ctx context.Context, c tv.Conf) []check.Check
}

// Sessions tell what plays (session.Manager).
type Sessions interface {
	Status() (session.Status, bool)
}

type Server struct {
	Lib      Library
	TV       TV
	Sessions Sessions
	Player   *player.Player
	Relay    http.Handler      // serves /s/
	Videos   *youtube.Resolver // YouTube through yt-dlp; nil or without a program: off
	Version  string
	Log      *slog.Logger

	// The settings page (settings.go). Path is the config file it writes; Apply hands saved
	// settings to the FileFin client, the TV, the relay and the sessions. Without a config
	// (SetConfig never called, as in most tests) there is no setup gate.
	Path          string
	Apply         func(c *config.Config)
	VerifyFileFin func(ctx context.Context, base, token string) error   // nil: filefin.Verify
	ProbeLive     func(ctx context.Context, url string) (string, error) // nil: relay.Probe
	cfgMu         sync.RWMutex                                          // guards cfg
	cfg           *config.Config

	pages map[string]*template.Template
	nowT  *template.Template
}

//go:embed templates static
var files embed.FS

var funcs = template.FuncMap{
	"clock": clock,
	"ms":    func(ms int64) string { return clock(int(ms / 1000)) },
	"size": func(n int64) string {
		if n >= 1<<30 {
			return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
		}
		return fmt.Sprintf("%d MB", n>>20)
	},
}

// clock is seconds as h:mm:ss, or m:ss under an hour.
func clock(s int) string {
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func (s *Server) parse() error {
	s.pages = map[string]*template.Template{}
	for _, p := range []string{"home", "browse", "media", "search", "error", "remote", "settings", "live", "youtube"} {
		t, err := template.New("").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/grid.html", "templates/now.html", "templates/"+p+".html")
		if err != nil {
			return err
		}
		s.pages[p] = t
	}
	var err error
	s.nowT, err = template.New("").Funcs(funcs).ParseFS(files, "templates/now.html")
	return err
}

// Handler is the page and the relay on one mux, with cross-origin POSTs refused.
func (s *Server) Handler() (http.Handler, error) {
	if err := s.parse(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /browse", s.browse)
	mux.HandleFunc("GET /media", s.media)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /poster", s.poster)
	mux.HandleFunc("POST /play", s.play)
	mux.HandleFunc("POST /stop", s.stop)
	mux.HandleFunc("POST /key", s.key)
	mux.HandleFunc("POST /volume", s.volume)
	mux.HandleFunc("POST /next", s.next)
	mux.HandleFunc("POST /subtitle", s.subtitle)
	mux.HandleFunc("POST /audio", s.audio)
	mux.HandleFunc("GET /now", s.now)
	mux.HandleFunc("GET /remote", s.remote)
	mux.HandleFunc("GET /live", s.live)
	mux.HandleFunc("GET /youtube", s.youtubePage)
	mux.HandleFunc("POST /youtube", s.playYouTube)
	mux.HandleFunc("/api/youtube", s.apiYouTube) // POST and its preflight; checks the Origin itself
	mux.HandleFunc("GET /settings", s.settings)
	mux.HandleFunc("POST /settings", s.saveSettings)
	mux.HandleFunc("POST /verify", s.verify)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "tvcast %s\n", s.Version)
	})
	mux.Handle("GET /static/", http.FileServerFS(files))
	mux.Handle("/s/", s.Relay)
	cop := http.NewCrossOriginProtection()
	cop.AddInsecureBypassPattern("/api/youtube") // the browser add-on; apiYouTube refuses web pages
	return cop.Handler(s.gate(mux)), nil
}

// view is what every page template gets; each page uses its part.
type view struct {
	Title   string
	Q       string
	Notice  string
	Error   string
	Problem *tv.Problem // why the TV did not do it: a box with the steps

	Rows   []row
	Crumbs []filefin.Category
	Cats   []filefin.Category
	Items  []filefin.MediaSummary
	Media  *filefin.Media
	Files  []fileView
	Search bool
	Remote bool  // the remote page: no strip in the bar
	Now    *now  // the remote page renders the state; other pages let the script fetch it
	Back   *back // the remote page's link to a media page
	Next   string
	Subs   []subOption   // the Subtitles select; none = no select
	Sub    string        // its value: FileFin's language, or the session's
	Set    *settingsView // the settings page
	Setup  bool          // not set up yet: no search, no remote strip

	Channels []config.Channel // the Live page
	LiveNow  bool             // a live channel plays: no seek buttons
	Tracks   []string         // the Audio select: a live channel's tracks; under two = no select
	Track    string           // its value: the track that plays
	BackLive bool             // the remote page links back to the Live page

	YouTube     bool // the navbar's YouTube link: YouTube is on
	YouTubeOff  bool // the YouTube page: say how to switch it on
	BackYouTube bool // the remote page links back to the YouTube page
}

func (s *Server) render(w http.ResponseWriter, page string, status int, v view) {
	v.Setup = s.incomplete()
	v.LiveNow = s.liveNow()
	v.YouTube = s.youtubeOn()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages[page].ExecuteTemplate(w, "layout", v); err != nil {
		s.Log.Error("web: template", "page", page, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, filefin.ErrNotFound) {
		status = http.StatusNotFound
	} else {
		s.Log.Warn("web: "+what, "err", err)
	}
	s.render(w, "error", status, view{Title: "Error", Error: what + ": " + err.Error()})
}

// redirect answers 303 with a relative Location, so it stays under a proxy's path prefix.
func redirect(w http.ResponseWriter, loc string) {
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusSeeOther)
}

// fromScript: remote.js sent the form; it wants a status, not a page.
func fromScript(r *http.Request) bool { return r.Header.Get("X-Tvcast") == "fetch" }

// answerScript is 204, or 502 with the error as plain text for the script to show (409 for the
// refusals that are not failures).
func answerScript(w http.ResponseWriter, err error) {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	status := http.StatusBadGateway
	if errors.Is(err, tv.ErrNothingPlaying) || errors.Is(err, player.ErrNoNext) || errors.Is(err, player.ErrTooSoon) || errors.Is(err, player.ErrNoTrack) || errors.Is(err, errLive) {
		status = http.StatusConflict
	}
	w.WriteHeader(status)
	io.WriteString(w, sentence(err))
}

// errorPage is the error page for err: the box when its cause is named.
func (s *Server) errorPage(w http.ResponseWriter, err error) {
	v := view{Title: "Error"}
	if p, ok := tv.Explain(err); ok {
		v.Problem = p
	} else {
		v.Error = err.Error()
	}
	s.render(w, "error", http.StatusBadGateway, v)
}

// sentence is the error as the page says it: a named cause as its title and first step.
func sentence(err error) string {
	if p, ok := tv.Explain(err); ok {
		return p.Line()
	}
	switch {
	case errors.Is(err, tv.ErrNothingPlaying):
		return "Nothing is playing."
	case errors.Is(err, player.ErrNoNext):
		return "There is no next episode."
	case errors.Is(err, player.ErrTooSoon):
		return "Just a moment: the TV is still starting the last change."
	case errors.Is(err, errLive):
		return "Live TV has no pause or seeking: press Stop, and start the channel again from Live."
	}
	return err.Error()
}
