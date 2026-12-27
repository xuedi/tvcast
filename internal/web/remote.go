package web

// The remote: its buttons, the volume, now playing, the remote page.

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/tv"
)

// key is one of the remote's buttons. Without the script it goes back to the page it came from
// (the Referer: CrossOriginProtection has already refused other origins), or on an error to the
// remote page, which shows it.
func (s *Server) key(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("k")
	if _, ok := tv.Keys[name]; !ok {
		http.Error(w, "no such button", http.StatusBadRequest)
		return
	}
	s.Log.Info("web: key asked", "key", name)
	var err error
	if liveKeys[name] && s.liveNow() {
		err = errLive // a page from before the live play still shows the button
	} else {
		err = s.TV.Key(r.Context(), name)
	}
	if fromScript(r) {
		answerScript(w, err)
		return
	}
	if err != nil {
		redirect(w, withError("remote", err))
		return
	}
	back := "remote"
	if ref, perr := url.Parse(r.Referer()); perr == nil && r.Referer() != "" && (ref.Host == "" || ref.Host == r.Host) {
		back = ref.String()
	}
	redirect(w, back)
}

// volume sets the TV's volume to v=0…100: the remote page's script counts + and − on the page and
// sends the value once they rest (without the script the buttons send key events, as before).
func (s *Server) volume(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PostFormValue("v"))
	if err != nil || n < 0 || n > 100 {
		http.Error(w, "volume 0-100", http.StatusBadRequest)
		return
	}
	s.Log.Info("web: volume asked", "volume", n)
	err = s.TV.SetVolume(r.Context(), n)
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

// now is what the strip and the remote page show: VLC's state and the volume, and when it is
// tvcast's session (VLC reports the title tvcast sent): the media page, the length, autoplay.
type now struct {
	tv.State
	Err      string
	Media    string // media id; "" = no link
	Length   int64  // ms; 0 = not known
	Autoplay string // "Next: S01E03 by itself (2 of 3)"
	Sub      string // "EN": the subtitle shown
	SubNote  string // "no English subtitle": one was asked for and is not shown
	Live     bool   // a live channel: "Live" instead of a position
	Unplayed string // the last play VLC never showed: why, in a few words

	problem *tv.Problem // the TV's or the last play's, for the remote page's box
}

func (s *Server) readNow(r *http.Request) *now {
	st, err := s.TV.State(r.Context())
	n := &now{State: st}
	if p, ok := tv.Explain(err); ok {
		n.Err, n.problem = "TV: "+p.Title, p
	} else if err != nil {
		n.Err = "The TV does not answer."
	}
	if err == nil && !st.DryRun {
		if p := s.lastUnplayed(st); p != nil {
			n.Unplayed, n.problem = p.Title, p
		}
	}
	if ss, ok := s.Sessions.Status(); ok && st.Active() && st.Title == ss.Sent {
		n.Media, n.Length, n.Live = ss.Media, ss.Length, ss.Live
		if ss.Running && ss.Autoplay > 0 && ss.Next != "" {
			n.Autoplay = fmt.Sprintf("Next: %s by itself (%d of %d)", ss.Next, ss.Chain+1, player.AutoplayMax)
		}
		switch {
		case ss.SubOn && ss.Lang == "und":
			n.Sub = "SUB"
		case ss.SubOn:
			n.Sub = strings.ToUpper(ss.Lang)
		case ss.Lang != "":
			n.SubNote = "no " + ss.SubName + " subtitle"
		}
	}
	return n
}

// now is the fragment the script swaps in every few seconds.
func (s *Server) now(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.nowT.ExecuteTemplate(w, "now", s.readNow(r)); err != nil {
		s.Log.Error("web: template", "page", "now", "err", err)
	}
}

// remote is the remote page. It links back to the media page it was opened from (?id=, the
// strip's ⋯ carries it), else to the session's.
func (s *Server) remote(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := view{Title: "Remote", Remote: true, Now: s.readNow(r), Error: q.Get("error"), Notice: q.Get("note"), Problem: problemFrom(q)}
	if v.Problem == nil {
		v.Problem = v.Now.problem
	}
	ss, ok := s.Sessions.Status()
	if ok && ss.Web {
		v.BackYouTube = true
	} else if ok && ss.Live {
		v.BackLive = true
		v.Tracks, v.Track = s.Player.AudioTracks(ss)
	} else if ok {
		v.Back = &back{ID: ss.Media, Title: ss.Title}
		v.Next = ss.Next
		// the Subtitles select while the session plays
		if player.Plays(v.Now.State, ss) {
			if m, err := s.Lib.Media(r.Context(), ss.Media); err == nil {
				v.Subs, v.Sub = subOptions(m), ss.Lang
			}
		}
	}
	if id := r.URL.Query().Get("id"); filefin.ValidID(id) && (v.Back == nil || v.Back.ID != id) {
		v.Back = &back{ID: id, Title: "Back to the media page"}
		if m, err := s.Lib.Media(r.Context(), id); err == nil {
			v.Back.Title = m.Title
		}
	}
	s.render(w, "remote", http.StatusOK, v)
}
