package web

// The pages that read FileFin: home rows, categories, search, a media page, posters.

import (
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
)

// back is the remote page's link to a media page.
type back struct{ ID, Title string }

type row struct {
	Title string
	filefin.HomeRow
	More template.URL // the row in full, from FileFin's own search string; "" when it all fits
}

// moreLink is "search?<the row's search>", re-encoded from the parameters search passes on.
func moreLink(r filefin.HomeRow) template.URL {
	if r.Total <= len(r.Items) {
		return ""
	}
	in, err := url.ParseQuery(r.Search)
	if err != nil {
		return ""
	}
	q := url.Values{}
	for _, k := range searchParams {
		if v := in.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	return template.URL("search?" + q.Encode())
}

type fileView struct {
	filefin.File
	Label  string
	Resume int // seconds; 0 = nothing to resume
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	h, err := s.Lib.Home(r.Context())
	if err != nil {
		s.fail(w, "reading FileFin's home rows", err)
		return
	}
	v := view{Title: "Home", Rows: []row{
		{Title: "Continue", HomeRow: h.Continue}, {Title: "Favourites", HomeRow: h.Favorites},
		{Title: "Recently added", HomeRow: h.Recent}, {Title: "Unwatched", HomeRow: h.Unwatched},
	}}
	v.Rows = slices.DeleteFunc(v.Rows, func(r row) bool { return len(r.Items) == 0 })
	for i := range v.Rows {
		v.Rows[i].More = moreLink(v.Rows[i].HomeRow)
	}
	s.render(w, "home", http.StatusOK, v)
}

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	cats, err := s.Lib.Categories(r.Context())
	if err != nil {
		s.fail(w, "reading FileFin's categories", err)
		return
	}
	slices.SortStableFunc(cats, func(a, b filefin.Category) int {
		if a.Position != b.Position {
			return a.Position - b.Position
		}
		return strings.Compare(a.Display(), b.Display())
	})
	var id int64
	if q := r.URL.Query().Get("id"); q != "" {
		if id, err = strconv.ParseInt(q, 10, 64); err != nil {
			s.fail(w, "browse", filefin.ErrNotFound)
			return
		}
	}
	v := view{Title: "Categories"}
	byID := map[int64]filefin.Category{}
	for _, c := range cats {
		byID[c.ID] = c
		if c.ParentID == id && !(c.Empty && c.Media == 0) {
			v.Cats = append(v.Cats, c)
		}
	}
	if id != 0 {
		c, ok := byID[id]
		if !ok {
			s.fail(w, "browse", filefin.ErrNotFound)
			return
		}
		v.Title = c.Display()
		for p, ok := c, true; ok && len(v.Crumbs) < 32; p, ok = byID[p.ParentID] {
			v.Crumbs = append([]filefin.Category{p}, v.Crumbs...)
		}
		if v.Items, err = s.Lib.CategoryMedia(r.Context(), id); err != nil {
			s.fail(w, "reading the category", err)
			return
		}
	}
	s.render(w, "browse", http.StatusOK, v)
}

// searchParams are the GET /api/search parameters passed through; a home row's "more" link
// carries them too.
var searchParams = []string{"q", "field", "status", "fav", "sort", "dir"}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := url.Values{}
	for _, k := range searchParams {
		if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
			q.Set(k, v)
		}
	}
	v := view{Title: "Search", Q: q.Get("q"), Search: len(q) > 0}
	if len(q) > 0 {
		var err error
		if v.Items, err = s.Lib.Search(r.Context(), q); err != nil {
			s.fail(w, "searching FileFin", err)
			return
		}
	}
	s.render(w, "search", http.StatusOK, v)
}

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	m, err := s.Lib.Media(r.Context(), r.URL.Query().Get("id"))
	if err != nil {
		s.fail(w, "reading the media", err)
		return
	}
	v := view{Title: m.Title, Media: m, Subs: subOptions(m), Sub: m.Subtitle}
	for _, f := range m.Files {
		fv := fileView{File: f, Label: player.Label(m, f)}
		if f.Index == m.ContinueIndex && m.ContinueSeconds > 0 {
			fv.Resume = m.ContinueSeconds
		}
		v.Files = append(v.Files, fv)
	}
	switch q := r.URL.Query(); {
	case q.Get("problem") != "":
		v.Problem = problemFrom(q)
	case q.Get("error") != "":
		v.Error = q.Get("error")
	case q.Has("playing") && q.Get("note") != "":
		v.Notice = "Playing on the TV, " + q.Get("note") + "."
	case q.Has("playing"):
		v.Notice = "Playing on the TV."
	case q.Has("stopped"):
		v.Notice = "Stopped."
	}
	s.render(w, "media", http.StatusOK, v)
}

func (s *Server) poster(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !filefin.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	size := r.URL.Query().Get("size")
	if size != "tile" && size != "detail" {
		size = "tile"
	}
	resp, err := s.Lib.Raw(r.Context(), "/api/media/"+id+"/poster", "size="+size, nil)
	if err != nil {
		http.Error(w, "FileFin did not answer", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "no poster", resp.StatusCode)
		return
	}
	for _, k := range []string{"Content-Type", "Content-Length", "Last-Modified"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	io.Copy(w, resp.Body)
}
