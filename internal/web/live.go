package web

// Live channels: the Live page lists the channels kept in the
// settings, a title and a stream URL each, and plays one on the TV through the relay's live
// tickets. A live play is a session too, so Stop, volume and Now playing work; it reports nothing
// to FileFin, has no next episode, and has no pause or seeking: live TV is stopped and started
// again.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/xuedi/tvcast/internal/check"
	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/relay"
)

// liveKeys are the remote's buttons a live channel has none of: pause and seeking. Live TV is
// stopped and started again instead.
var liveKeys = map[string]bool{"playpause": true, "back30": true, "fwd30": true, "back300": true, "fwd300": true}

var errLive = errors.New("a live channel has no pause or seeking")

// liveNow: a live channel's session is running.
func (s *Server) liveNow() bool {
	ss, ok := s.Sessions.Status()
	return ok && ss.Running && ss.Live
}

func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	v := view{Title: "Live"}
	if c := s.config(); c != nil {
		v.Channels = c.Channels
	}
	q := r.URL.Query()
	if i, err := strconv.Atoi(q.Get("playing")); err == nil && i >= 0 && i < len(v.Channels) {
		v.Notice = "Playing " + v.Channels[i].Title + " on the TV."
	}
	if e := q.Get("error"); e != "" {
		v.Error = e
	}
	v.Problem = problemFrom(q)
	s.render(w, "live", http.StatusOK, v)
}

// playLive plays channel=<n> of the settings.
func (s *Server) playLive(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	i, err := strconv.Atoi(r.PostFormValue("channel"))
	if c == nil || err != nil || i < 0 || i >= len(c.Channels) {
		http.Error(w, "no such channel", http.StatusBadRequest)
		return
	}
	if err := s.Player.PlayLive(r.Context(), c.Channels[i]); err != nil {
		redirect(w, withError("live", err))
		return
	}
	redirect(w, "live?playing="+strconv.Itoa(i))
}

// audio switches the live channel that plays to its track audio= (the remote page's select): the
// channel starts again with it.
func (s *Server) audio(w http.ResponseWriter, r *http.Request) {
	err := s.Player.SwitchAudio(r.Context(), r.PostFormValue("audio"))
	if fromScript(r) {
		answerScript(w, err)
		return
	}
	if err != nil {
		redirect(w, withError("remote", err))
		return
	}
	redirect(w, "remote")
}

// postedRows are the Live channels box's rows as sent, empty ones included.
func postedRows(r *http.Request) []config.Channel {
	titles, urls := r.PostForm["ch_title"], r.PostForm["ch_url"]
	var rows []config.Channel
	for i := range min(len(titles), len(urls)) {
		rows = append(rows, config.Channel{Title: strings.TrimSpace(titles[i]), URL: strings.TrimSpace(urls[i])})
	}
	return rows
}

// channelsFrom reads the Live channels box: rows of ch_title and ch_url in order, then the button
// pressed (move=up:<n> or down:<n>, remove=<n>), then empty rows dropped.
func channelsFrom(r *http.Request) ([]config.Channel, bool) {
	titles, urls := r.PostForm["ch_title"], r.PostForm["ch_url"]
	if len(titles) != len(urls) {
		return nil, false
	}
	var chs []config.Channel
	for i := range titles {
		chs = append(chs, config.Channel{Title: strings.TrimSpace(titles[i]), URL: strings.TrimSpace(urls[i])})
	}
	if dir, n, ok := strings.Cut(r.PostFormValue("move"), ":"); ok {
		i, err := strconv.Atoi(n)
		switch {
		case err != nil || i < 0 || i >= len(chs):
		case dir == "up" && i > 0:
			chs[i-1], chs[i] = chs[i], chs[i-1]
		case dir == "down" && i+1 < len(chs):
			chs[i], chs[i+1] = chs[i+1], chs[i]
		}
	}
	if i, err := strconv.Atoi(r.PostFormValue("remove")); err == nil && i >= 0 && i < len(chs) {
		chs = append(chs[:i], chs[i+1:]...)
	}
	out := chs[:0]
	for _, ch := range chs {
		if ch.Title != "" || ch.URL != "" {
			out = append(out, ch)
		}
	}
	return out, true
}

// checkChannel tries a stream URL the way the relay would fetch it.
func (s *Server) checkChannel(ctx context.Context, ch config.Channel) check.Check {
	name := ch.Title
	if name == "" {
		name = "Channel"
	}
	if ch.URL == "" {
		return check.Check{Name: name, Result: check.Fail, Text: "No stream URL."}
	}
	probe := s.ProbeLive
	if probe == nil {
		probe = relay.Probe
	}
	what, err := probe(ctx, ch.URL)
	if err != nil {
		return check.Check{Name: name, Result: check.Fail, Text: err.Error()}
	}
	return check.Check{Name: name, Result: check.Pass, Text: "answers: " + what + "."}
}
