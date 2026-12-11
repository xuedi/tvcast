package web

// YouTube: a page to paste a link and play it on the TV (POST /youtube), and /api/youtube, the
// same for the browser add-on. Both ask yt-dlp (internal/youtube) where the video's stream is,
// every time, and play it through the relay; tvcast keeps nothing of it.
//
// /api/youtube is the one route a request from another origin may use, and only a browser
// add-on's: a web page cannot send a moz-extension:// or chrome-extension:// Origin, so no
// website, YouTube's own scripts included, can start a play through it. The add-on asks
// from its background script with a CORS preflight, answered for those origins alone.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/xuedi/tvcast/internal/check"
	"github.com/xuedi/tvcast/internal/youtube"
)

var errNotYouTube = errors.New("that is not a link to a YouTube video")

// youtubeOn: a yt-dlp program is set.
func (s *Server) youtubeOn() bool { return s.Videos.On() }

func (s *Server) youtubePage(w http.ResponseWriter, r *http.Request) {
	v := view{Title: "YouTube", YouTubeOff: !s.youtubeOn()}
	q := r.URL.Query()
	if q.Get("playing") != "" {
		if ss, ok := s.Sessions.Status(); ok && ss.Web {
			v.Notice = "Playing " + ss.Title + " on the TV."
		}
	}
	v.Error = q.Get("error")
	v.Problem = problemFrom(q)
	s.render(w, "youtube", http.StatusOK, v)
}

// playYouTube is the page's form: link=, and t= to start elsewhere than the link says.
func (s *Server) playYouTube(w http.ResponseWriter, r *http.Request) {
	if _, err := s.startYouTube(r.Context(), r.PostFormValue("link"), r.PostFormValue("t")); err != nil {
		redirect(w, withError("youtube", err))
		return
	}
	redirect(w, "youtube?playing=1")
}

// startYouTube plays the video link names, from t when it is given (seconds, or YouTube's 1m30s),
// else from the link's own t=. It returns the video's title.
func (s *Server) startYouTube(ctx context.Context, link, t string) (string, error) {
	if !s.youtubeOn() {
		return "", youtube.ErrOff
	}
	l, ok := youtube.ParseLink(link)
	if !ok {
		return "", errNotYouTube
	}
	if sec, ok := youtube.ParseTime(t); ok {
		l.Start = int64(sec * 1000)
	}
	s.Log.Info("web: youtube asked", "video", l.ID, "start_ms", l.Start)
	v, err := s.Videos.Resolve(ctx, l.ID)
	if err != nil {
		s.Log.Warn("web: youtube: yt-dlp found nothing to play", "video", l.ID, "err", err)
		return "", err
	}
	if err := s.Player.PlayVideo(ctx, v, s.Videos.Max(), l.Start); err != nil {
		return "", err
	}
	return v.Title, nil
}

// apiAnswer is what /api/youtube answers.
type apiAnswer struct {
	OK      bool   `json:"ok"`
	Title   string `json:"title,omitempty"`
	Error   string `json:"error,omitempty"`
	Version string `json:"version,omitempty"` // GET: tvcast's version
	YouTube *bool  `json:"youtube,omitempty"` // GET: YouTube is on
}

func answerJSON(w http.ResponseWriter, status int, a apiAnswer) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(a)
}

// extensionOrigin: the Origin of a browser add-on, which no web page can send.
func extensionOrigin(o string) bool {
	return strings.HasPrefix(o, "moz-extension://") || strings.HasPrefix(o, "chrome-extension://")
}

// sameOrigin: the request comes from tvcast's own page.
func sameOrigin(r *http.Request, o string) bool {
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && o != "" && u.Host == r.Host
}

// apiYouTube is POST /api/youtube (JSON {"url": …, "t": seconds}, or a form) and its preflight,
// and GET /api/youtube, which says whether this is tvcast and YouTube is on (the add-on's Test).
func (s *Server) apiYouTube(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	switch {
	case extensionOrigin(o):
		w.Header().Set("Access-Control-Allow-Origin", o)
		w.Header().Set("Vary", "Origin")
	case o == "" && r.Header.Get("Sec-Fetch-Site") == "", sameOrigin(r, o):
		// a program such as curl, or tvcast's own page
	default:
		s.Log.Warn("web: youtube: refused a request from a web page", "origin", o)
		answerJSON(w, http.StatusForbidden, apiAnswer{Error: "Only the tvcast browser add-on and tvcast's own page may start plays here."})
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Access-Control-Allow-Methods", "POST")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		on := s.youtubeOn() && !s.incomplete()
		answerJSON(w, http.StatusOK, apiAnswer{OK: true, Version: s.Version, YouTube: &on})
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		answerJSON(w, http.StatusMethodNotAllowed, apiAnswer{Error: "POST a link."})
		return
	}
	if s.incomplete() {
		answerJSON(w, http.StatusServiceUnavailable, apiAnswer{Error: "tvcast is not set up yet: open its Settings page."})
		return
	}
	if !s.youtubeOn() {
		answerJSON(w, http.StatusNotFound, apiAnswer{Error: "YouTube is off in tvcast: set the yt-dlp program in its Settings."})
		return
	}
	var in struct {
		URL string          `json:"url"`
		T   json.RawMessage `json:"t"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	t := ""
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			answerJSON(w, http.StatusBadRequest, apiAnswer{Error: "Not the JSON tvcast reads: {\"url\": …, \"t\": seconds}."})
			return
		}
		t = strings.Trim(string(in.T), `"`)
	} else {
		in.URL, t = r.PostFormValue("url"), r.PostFormValue("t")
	}
	title, err := s.startYouTube(r.Context(), in.URL, t)
	switch {
	case errors.Is(err, errNotYouTube):
		answerJSON(w, http.StatusBadRequest, apiAnswer{Error: sentence(err)})
	case err != nil:
		answerJSON(w, http.StatusBadGateway, apiAnswer{Error: sentence(err)})
	default:
		answerJSON(w, http.StatusOK, apiAnswer{OK: true, Title: title})
	}
}

// runner is how yt-dlp is run: the resolver's (tests fake it), else for real.
func (s *Server) runner() youtube.Runner {
	if s.Videos != nil {
		return s.Videos.Run
	}
	return nil
}

// checkYouTube runs the yt-dlp program bin and resolves youtube.TestVideo with it.
func (s *Server) checkYouTube(ctx context.Context, bin string, max int) check.Check {
	name := "YouTube"
	if bin == "" {
		return check.Check{Name: name, Result: check.Info, Text: "No yt-dlp program: YouTube is off."}
	}
	ver, v, err := youtube.Check(ctx, s.runner(), bin, youtube.TestVideo, max)
	if err != nil {
		return check.Check{Name: name, Result: check.Fail, Text: err.Error()}
	}
	what := fmt.Sprintf("HLS, H.264 up to %dp with sound", max)
	if v.Master == "" {
		what = fmt.Sprintf("only a plain stream, %dp", v.Height)
	}
	return check.Check{Name: name, Result: check.Pass, Text: "yt-dlp " + ver + " finds a test video's stream (" + what + ")."}
}
