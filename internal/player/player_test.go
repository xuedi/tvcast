package player

import (
	"testing"

	"github.com/xuedi/tvcast/internal/filefin"
)

func TestPickSubtitle(t *testing.T) {
	f := filefin.File{Subtitles: []filefin.Subtitle{
		{Index: 0, Lang: "en", Flags: []string{"forced"}}, {Index: 1, Lang: "de"}, {Index: 2, Lang: "en"},
		{Index: 3}, {Index: 4, Lang: "fr", Flags: []string{"forced"}}, {Index: 5, Lang: "fr", Flags: []string{"forced"}},
	}}
	for lang, want := range map[string]int{"en": 2, "de": 1, "und": 3, "fr": 4, "it": -1, "": -1} {
		got, ok := PickSubtitle(f, lang)
		if (want < 0) == ok || ok && got.Index != want {
			t.Errorf("%q: %d %v, want %d", lang, got.Index, ok, want)
		}
	}
}

func TestLabel(t *testing.T) {
	film := &filefin.Media{Files: []filefin.File{{Index: 0}}}
	show := &filefin.Media{Files: []filefin.File{{Index: 0, Season: 1, Episode: 2}, {Index: 1, Name: "Extras"}}}
	for _, c := range []struct {
		m    *filefin.Media
		f    filefin.File
		want string
	}{{film, film.Files[0], "Film"}, {show, show.Files[0], "S01E02"}, {show, show.Files[1], "Extras"}} {
		if got := Label(c.m, c.f); got != c.want {
			t.Errorf("Label(%+v) = %q, want %q", c.f, got, c.want)
		}
	}
}
