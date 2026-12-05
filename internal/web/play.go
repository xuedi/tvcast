package web

// The play buttons: a file of an item, the next episode, Stop, the subtitle of what plays.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
)

// play starts a file from the media page. The page's one form sends play=<file>:<resume|start>,
// auto=1 for "then the next episodes", and sub=<language> ("" = off) when the item has sidecars;
// file= and from= are the same in two fields. Without sub= FileFin's remembered language plays.
func (s *Server) play(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("channel") != "" { // the Live page
		s.playLive(w, r)
		return
	}
	id := r.FormValue("id")
	file, from := r.FormValue("file"), r.FormValue("from")
	if p := r.FormValue("play"); p != "" {
		file, from, _ = strings.Cut(p, ":")
	}
	n, err := strconv.Atoi(file)
	if err != nil {
		http.Error(w, "bad file", http.StatusBadRequest)
		return
	}
	m, err := s.Lib.Media(r.Context(), id)
	if err != nil {
		s.fail(w, "reading the media", err)
		return
	}
	f, ok := m.File(n)
	if !ok {
		http.Error(w, "no such file", http.StatusBadRequest)
		return
	}
	var position int64
	if from == "resume" && f.Index == m.ContinueIndex {
		position = int64(m.ContinueSeconds) * 1000
	}
	autoplay := 0
	if r.FormValue("auto") == "1" && len(m.Files) > 1 {
		autoplay = player.AutoplayMax
	}
	lang, chosen := m.Subtitle, r.Form.Has("sub")
	if chosen {
		lang = r.FormValue("sub")
	}
	if !filefin.ValidLang(lang) {
		http.Error(w, "bad language", http.StatusBadRequest)
		return
	}
	back := "media?id=" + url.QueryEscape(m.ID)
	note, err := s.Player.Play(r.Context(), m, f, position, autoplay, 0, lang)
	if err != nil {
		redirect(w, back+"&error="+url.QueryEscape(err.Error()))
		return
	}
	if chosen {
		s.Player.StoreLang(r.Context(), m, lang)
	}
	back += "&playing=" + strconv.Itoa(f.Index)
	if note != "" {
		back += "&note=" + url.QueryEscape(note)
	}
	redirect(w, back)
}

// next plays the episode after the session's (the running one, or the last one that ended), from
// its start. A press: with autoplay on, the row starts over at AutoplayMax.
func (s *Server) next(w http.ResponseWriter, r *http.Request) {
	err := s.Player.Next(r.Context())
	if fromScript(r) {
		answerScript(w, err)
		return
	}
	if err != nil {
		redirect(w, "remote?error="+url.QueryEscape(sentence(err)))
		return
	}
	redirect(w, "remote")
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	s.Log.Info("web: stop asked")
	err := s.Player.Stop(r.Context())
	if fromScript(r) {
		answerScript(w, err)
		return
	}
	back := "./"
	if r.FormValue("from") == "remote" {
		back = "remote"
	}
	if id := r.FormValue("id"); filefin.ValidID(id) {
		back = "media?id=" + id
		if err != nil {
			redirect(w, back+"&error="+url.QueryEscape(err.Error()))
			return
		}
		redirect(w, back+"&stopped")
		return
	}
	if err != nil {
		s.render(w, "error", http.StatusBadGateway, view{Title: "Error", Error: err.Error()})
		return
	}
	redirect(w, back)
}

// subtitle switches the subtitle of what plays (the remote page's select): the same file again,
// on a new ticket, at the live position, with the subtitle in sub= or none.
func (s *Server) subtitle(w http.ResponseWriter, r *http.Request) {
	lang := r.FormValue("sub")
	if !filefin.ValidLang(lang) {
		http.Error(w, "bad language", http.StatusBadRequest)
		return
	}
	note, err := s.Player.SwitchSubtitle(r.Context(), lang)
	if fromScript(r) {
		answerScript(w, err)
		return
	}
	switch {
	case err != nil:
		redirect(w, "remote?error="+url.QueryEscape(sentence(err)))
	case note != "":
		redirect(w, "remote?note="+url.QueryEscape("Switched, "+note+"."))
	default:
		redirect(w, "remote")
	}
}

// subOption is one choice of the Subtitles select.
type subOption struct{ Lang, Name string }

// subOptions are the languages of the item's sidecars, in the order they first appear; FileFin's
// remembered one is added when no file has it, so the select never turns it off unasked.
func subOptions(m *filefin.Media) []subOption {
	var out []subOption
	seen := map[string]bool{}
	for _, f := range m.Files {
		for _, s := range f.Subtitles {
			if l := s.Language(); !seen[l] {
				seen[l] = true
				out = append(out, subOption{l, player.LangName(m, l)})
			}
		}
	}
	if len(out) > 0 && m.Subtitle != "" && !seen[m.Subtitle] {
		out = append(out, subOption{m.Subtitle, player.LangName(m, m.Subtitle)})
	}
	return out
}
