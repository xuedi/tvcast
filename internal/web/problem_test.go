package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
)

var adbOff = tv.ProblemFor(tv.ADBOff, "failed to connect to '192.168.1.20:5555': Connection refused")

// follow is the page a redirect leads to.
func follow(t *testing.T, h http.Handler, w interface{ Header() http.Header }) string {
	t.Helper()
	loc := w.Header().Get("Location")
	if loc == "" {
		t.Fatal("no redirect")
	}
	return get(h, "/"+loc).Body.String()
}

func hasBox(b string) bool {
	return strings.Contains(b, `<div class="error problem" role="alert">`) &&
		strings.Contains(b, "ADB debugging is off on the TV") &&
		strings.Contains(b, "Developer options → ADB debugging: On") &&
		strings.Contains(b, `<a href="settings#tv">Settings</a>`) &&
		strings.Contains(b, "Connection refused")
}

func TestProblemBoxOnEveryPage(t *testing.T) {
	h, fake, _ := setup(t)
	fake.err = adbOff

	// the media page, after Play and after Stop
	w := post(h, "/play", url.Values{"id": {"abcdef123456"}, "file": {"0"}})
	if !strings.Contains(w.Header().Get("Location"), "problem=adb-off") || !hasBox(follow(t, h, w)) {
		t.Errorf("media page after play: %q", w.Header().Get("Location"))
	}
	w = post(h, "/stop", url.Values{"id": {"abcdef123456"}})
	if !hasBox(follow(t, h, w)) {
		t.Errorf("media page after stop: %q", w.Header().Get("Location"))
	}

	// the Live page
	r := rig(t, withChannels())
	r.tv.err = adbOff
	w = post(r.h, "/play", url.Values{"channel": {"0"}})
	if !hasBox(follow(t, r.h, w)) {
		t.Errorf("live page: %q", w.Header().Get("Location"))
	}

	// the remote page, from a button without the script
	w = post(h, "/key", url.Values{"k": {"voldown"}})
	if b := follow(t, h, w); !hasBox(b) {
		t.Errorf("remote page: %q\n%s", w.Header().Get("Location"), b)
	}

	// the error page: Stop without a media page
	if w := post(h, "/stop", nil); w.Code != http.StatusBadGateway || !hasBox(w.Body.String()) {
		t.Errorf("error page: %d\n%s", w.Code, w.Body)
	}

	// the script: 502, the title and the first step
	if w := fetchPost(h, "/key", url.Values{"k": {"voldown"}}); w.Code != http.StatusBadGateway ||
		w.Body.String() != "ADB debugging is off on the TV. On the TV: Settings → My Fire TV → Developer options → ADB debugging: On (Android TV: USB debugging)." {
		t.Errorf("script: %d %q", w.Code, w.Body)
	}

	// an unknown cause in the query shows nothing; an error without a cause stays a line
	if b := get(h, "/media?id=abcdef123456&problem=nonsense").Body.String(); strings.Contains(b, "problem") && strings.Contains(b, `role="alert"`) {
		t.Errorf("a box for an unknown cause:\n%s", b)
	}
}

func TestNowNamesTheCause(t *testing.T) {
	h, fake, _ := setup(t)
	fake.stateErr = tv.ProblemFor(tv.KeyRefused, "error: device unauthorized.")
	b := get(h, "/now").Body.String()
	if !strings.Contains(b, `<a href="remote">TV: The TV has not accepted tvcast&#39;s key</a>`) || strings.Contains(b, "Allow USB") {
		t.Errorf("now line: %s", b)
	}
	if b := get(h, "/remote").Body.String(); !strings.Contains(b, "Allow USB debugging?") || !strings.Contains(b, `role="alert"`) {
		t.Errorf("remote page: no box\n%s", b)
	}
}

func TestNeverPlayedSaysWhy(t *testing.T) {
	c := complete()
	c.PublicURL, c.TV = "http://192.168.1.10:8096", "192.168.1.20:5555"
	r := rig(t, c)
	h, fake, ss := r.h, r.tv, r.ss
	fake.state = tv.State{VLC: 1}
	for _, tc := range []struct {
		u          session.Unplayed
		now, steps string
	}{
		{session.Unplayed{}, "did not fetch the stream", "The TV asks for it at http://192.168.1.10:8096"},
		{session.Unplayed{RefusedFrom: "192.168.1.77"}, "from another address", "from 192.168.1.77, and tvcast serves the stream only to the TV at 192.168.1.20."},
		{session.Unplayed{Fetched: true}, "VLC got the stream but did not play it", "See the TV&#39;s screen"},
	} {
		u := tc.u
		ss.status = session.Status{Session: session.Session{Media: "abcdef123456", Sent: "Film"}, End: session.NeverStarted, Unplayed: &u}
		if b := get(h, "/now").Body.String(); !strings.Contains(b, "Did not play: ") || !strings.Contains(b, tc.now) {
			t.Errorf("%+v: now line %s", u, b)
		}
		if b := get(h, "/remote").Body.String(); !strings.Contains(b, tc.steps) || !strings.Contains(b, `href="settings#tv"`) {
			t.Errorf("%+v: remote page lacks %q", u, tc.steps)
		}
	}
	fake.state = tv.State{VLC: 3, Title: "Other"} // something plays since: the note is gone
	if b := get(h, "/now").Body.String(); strings.Contains(b, "Did not play") {
		t.Errorf("still shown while VLC plays: %s", b)
	}
}
