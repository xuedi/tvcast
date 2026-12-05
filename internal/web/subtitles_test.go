package web

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
)

func TestMediaPageSelect(t *testing.T) {
	h, _, _ := setup(t)
	b := get(h, "/media?id=fedcba987654").Body.String()
	for _, want := range []string{`<select name="sub">`, `<option value="">Off</option>`,
		`<option value="en" selected>English</option>`, `<option value="de">Deutsch</option>`,
		`<option value="und">Unknown language</option>`} {
		if !strings.Contains(b, want) {
			t.Errorf("media page: no %q in\n%s", want, b)
		}
	}
	if strings.Index(b, `name="sub"`) > strings.Index(b, `class="files"`) || strings.Index(b, `name="sub"`) < strings.Index(b, `class="playform"`) {
		t.Error("the select is not in the play form above the files")
	}
	if b := get(h, "/media?id=abcdef123456").Body.String(); strings.Contains(b, `name="sub"`) {
		t.Error("a select on an item without sidecars")
	}
}

func TestPlayWithSubtitle(t *testing.T) {
	h, fake, _, ss, s := setupAll(t)
	lib := s.Lib.(*fakeLib)
	w := post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en"}})
	if w.Header().Get("Location") != "media?id=fedcba987654&playing=0" {
		t.Fatalf("got %q", w.Header().Get("Location"))
	}
	// the full English track (index 2), not the forced one, pushed under the ticket, then the play
	if strings.Join(fake.pushed, ",") != "TICKET.vtt:WEBVTT fedcba987654/0/2" || fake.sub != tv.SubDir+"/TICKET.vtt" {
		t.Fatalf("pushed %v, played with %q", fake.pushed, fake.sub)
	}
	if got := ss.starts[0]; got.Lang != "en" || got.SubName != "English" || !got.SubOn {
		t.Errorf("session %+v", got)
	}
	if len(lib.stored) != 0 {
		t.Errorf("stored %v: FileFin already had en", lib.stored)
	}

	// Off: no push, the folder emptied, and FileFin told
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {""}})
	if len(fake.pushed) != 1 || fake.cleaned != 1 || fake.sub != "" || strings.Join(lib.stored, ",") != "fedcba987654=" {
		t.Fatalf("off: pushed %v, cleaned %d, sub %q, stored %v", fake.pushed, fake.cleaned, fake.sub, lib.stored)
	}
	if got := ss.starts[1]; got.Lang != "" || got.SubOn {
		t.Errorf("off: session %+v", got)
	}

	// no select sent (an item without sidecars, or no form): FileFin's language, nothing stored
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"2:start"}})
	if fake.sub == "" || len(lib.stored) != 1 {
		t.Errorf("FileFin's language not used: sub %q, stored %v", fake.sub, lib.stored)
	}
	if w := post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en-US"}}); w.Code != 400 {
		t.Errorf("bad language: %d", w.Code)
	}
}

func TestPlayWithoutTheSubtitle(t *testing.T) {
	h, fake, _, ss, s := setupAll(t)
	lib := s.Lib.(*fakeLib)
	// S01E02 has no English sidecar: it plays without, and the page says so
	w := post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"1:start"}, "sub": {"en"}})
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "&playing=1&note=no+English+subtitle+for+S01E02") || fake.sub != "" || fake.cleaned != 1 {
		t.Fatalf("got %q, sub %q", loc, fake.sub)
	}
	if b := get(h, "/"+loc).Body.String(); !strings.Contains(b, "Playing on the TV, no English subtitle for S01E02.") {
		t.Errorf("no notice in\n%s", b)
	}
	if got := ss.starts[0]; got.Lang != "en" || got.SubOn {
		t.Errorf("session %+v", got)
	}
	// FileFin or the TV fail: the film plays anyway
	lib.subErr = errors.New("FileFin subtitle: 502 Bad Gateway")
	w = post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en"}})
	if !strings.Contains(w.Header().Get("Location"), "note=without+subtitles%3A+FileFin+subtitle") || fake.plays != 2 || fake.sub != "" {
		t.Errorf("FileFin failing: %q", w.Header().Get("Location"))
	}
	lib.subErr, fake.pushErr = nil, errors.New("push on the TV: no")
	w = post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en"}})
	if !strings.Contains(w.Header().Get("Location"), "note=without+subtitles%3A+push+on+the+TV") || fake.plays != 3 {
		t.Errorf("push failing: %q", w.Header().Get("Location"))
	}
}

func TestLanguageStoredOnlyWhenChangedAndNeverInADryRun(t *testing.T) {
	h, _, _, _, s := setupAll(t)
	lib := s.Lib.(*fakeLib)
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"de"}})
	if strings.Join(lib.stored, ",") != "fedcba987654=de" {
		t.Fatalf("stored %v", lib.stored)
	}
	s.Player.Set(testPublic, true)
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {""}})
	if len(lib.stored) != 1 {
		t.Errorf("stored in a dry run: %v", lib.stored)
	}
	// a failed play stores nothing
	s.Player.Set(testPublic, false)
	s.TV.(*fakeTV).err = errors.New("the TV does not answer ADB")
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {""}})
	if len(lib.stored) != 1 {
		t.Errorf("stored after a failed play: %v", lib.stored)
	}
}

func TestNextAndAutoplayKeepTheLanguage(t *testing.T) {
	h, fake, _, ss, s := setupAll(t)
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"de"}})
	fetchPost(h, "/next", nil)
	if got := ss.starts[1]; got.Lang != "de" || !got.SubOn || got.Label != "S01E02" ||
		!strings.HasSuffix(fake.pushed[len(fake.pushed)-1], ":WEBVTT fedcba987654/1/0") {
		t.Errorf("next: %+v, pushed %v", got, fake.pushed)
	}
	fake.state = tv.State{VLC: 1}
	s.Player.Autoplay(session.Session{Media: "fedcba987654", File: 0, Next: "S01E02", Autoplay: 3, Lang: "en"})
	if got := ss.starts[2]; got.Lang != "en" || got.SubOn { // S01E02 has no English one
		t.Errorf("autoplay: %+v", got)
	}
	if lib := s.Lib.(*fakeLib); strings.Join(lib.stored, ",") != "fedcba987654=de" {
		t.Errorf("next or autoplay stored a language: %v", lib.stored)
	}
}

func TestSwitchTooSoon(t *testing.T) {
	h, fake, _, _, _ := setupAll(t)
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en"}})
	fake.state = tv.State{VLC: 3, Title: "Harbour Watch S01E01", Position: 3000}
	w := fetchPost(h, "/subtitle", url.Values{"sub": {""}})
	if w.Code != 409 || !strings.Contains(w.Body.String(), "Just a moment") || fake.plays != 1 {
		t.Errorf("a switch right after the play: %d %q, plays %d", w.Code, w.Body, fake.plays)
	}
}

func TestSwitch(t *testing.T) {
	defer func(g time.Duration) { player.SwitchGap = g }(player.SwitchGap)
	player.SwitchGap = 0
	h, fake, tk, ss, s := setupAll(t)
	if w := fetchPost(h, "/subtitle", url.Values{"sub": {"de"}}); w.Code != 409 {
		t.Fatalf("nothing playing: %d", w.Code)
	}
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:resume"}, "sub": {"en"}})
	fake.state = tv.State{VLC: 3, Title: "Harbour Watch S01E01", Position: 600_000}

	b := get(h, "/remote").Body.String()
	for _, want := range []string{`<form action="subtitle" method="post" class="remote subform">`, `<select name="sub" data-send>`,
		`<option value="en" selected>English</option>`, `<button class="second set"`} {
		if !strings.Contains(b, want) {
			t.Errorf("remote page: no %q in\n%s", want, b)
		}
	}
	if b := get(h, "/now").Body.String(); !strings.Contains(b, `<span class="sub" title="Subtitles">EN</span>`) {
		t.Errorf("now: no EN in %s", b)
	}

	if w := fetchPost(h, "/subtitle", url.Values{"sub": {"de"}}); w.Code != 204 {
		t.Fatalf("switch: %d %s", w.Code, w.Body)
	}
	// the same file, a new ticket, the live position, the German file; one session
	if fake.title != "Harbour Watch S01E01" || fake.position != 600_000 || !strings.Contains(fake.url, "/s/TICKET2/api/media/fedcba987654/file/0") ||
		fake.sub != tv.SubDir+"/TICKET2.vtt" || !strings.HasSuffix(fake.pushed[1], ":WEBVTT fedcba987654/0/1") {
		t.Fatalf("played %+v", fake)
	}
	if len(ss.starts) != 1 || ss.replaced != 1 || strings.Join(ss.switches, ",") != "TICKET2 de Deutsch true" ||
		strings.Join(tk.kept, ",") != "TICKET2" || tk.revoked != 1 {
		t.Errorf("sessions %+v, tickets %+v", ss, tk)
	}
	if lib := s.Lib.(*fakeLib); strings.Join(lib.stored, ",") != "fedcba987654=de" {
		t.Errorf("stored %v", lib.stored)
	}

	// Off without the script: back to the remote page
	if w := post(h, "/subtitle", url.Values{"sub": {""}}); w.Header().Get("Location") != "remote" || fake.sub != "" {
		t.Errorf("off: %q, sub %q", w.Header().Get("Location"), fake.sub)
	}
	// a failed switch keeps the old ticket, so VLC plays on
	fake.err = errors.New("the TV does not answer ADB")
	fetchPost(h, "/subtitle", url.Values{"sub": {"en"}})
	if tk.kept[len(tk.kept)-1] != "TICKET3" || len(ss.switches) != 2 {
		t.Errorf("failed switch: kept %v, switches %v", tk.kept, ss.switches)
	}
	fake.err = nil

	// VLC plays something else: no switch
	fake.state = tv.State{VLC: 3, Title: "something else"}
	if w := fetchPost(h, "/subtitle", url.Values{"sub": {"en"}}); w.Code != 409 {
		t.Errorf("other title: %d", w.Code)
	}
	if b := get(h, "/remote").Body.String(); strings.Contains(b, "subform") {
		t.Error("a select while something else plays")
	}
	if w := post(h, "/subtitle", url.Values{"sub": {"../x"}}); w.Code != 400 {
		t.Errorf("bad language: %d", w.Code)
	}
}

func TestNowSaysNoSubtitle(t *testing.T) {
	h, fake, _, _, _ := setupAll(t)
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"1:start"}, "sub": {"en"}})
	fake.state = tv.State{VLC: 3, Title: "Harbour Watch S01E02", Position: 1000}
	if b := get(h, "/now").Body.String(); !strings.Contains(b, "no English subtitle") || strings.Contains(b, `class="sub"`) {
		t.Errorf("now: %s", b)
	}
}

func TestStopEmptiesTheFolder(t *testing.T) {
	h, fake, _ := setup(t)
	post(h, "/stop", nil)
	if fake.cleaned != 1 {
		t.Errorf("cleaned %d", fake.cleaned)
	}
}

func TestSwitchInADryRun(t *testing.T) {
	defer func(g time.Duration) { player.SwitchGap = g }(player.SwitchGap)
	player.SwitchGap = 0
	h, fake, _, ss, _ := setupAll(t)
	fake.state = tv.State{DryRun: true}
	post(h, "/play", url.Values{"id": {"fedcba987654"}, "play": {"0:start"}, "sub": {"en"}})
	ss.status.Running, ss.status.End = false, session.NotFollowed // what the manager says a moment later
	if b := get(h, "/remote").Body.String(); !strings.Contains(b, "subform") {
		t.Error("no select in a dry run")
	}
	if w := fetchPost(h, "/subtitle", url.Values{"sub": {"de"}}); w.Code != 204 || fake.plays != 2 || fake.position != 0 {
		t.Errorf("dry-run switch: %d, plays %d", w.Code, fake.plays)
	}
}
