package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xuedi/tvcast/internal/relay"
	"github.com/xuedi/tvcast/internal/tv"
)

type report struct {
	file          int
	position, dur float64
	event         string
}

type fakeLib struct {
	mu      sync.Mutex
	reports []report
}

func (f *fakeLib) Progress(_ context.Context, id string, file int, position, duration float64, event string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, report{file, position, duration, event})
	return nil
}

func (f *fakeLib) events() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reports {
		out = append(out, fmt.Sprintf("%s@%g/%g", r.event, r.position, r.dur))
	}
	return strings.Join(out, " ")
}

type fakeStreams struct{ info relay.Info }

func (f *fakeStreams) Info(string) (relay.Info, bool) { return f.info, true }

type fakeTV struct{ st tv.State }

func (f *fakeTV) State(context.Context) (tv.State, error) { return f.st, nil }

const title = "Harbour Watch S01E02"

// script drives one watch through readings taken every step, on the TV's clock (ms) and a wall
// clock that move together.
type script struct {
	t    *testing.T
	m    *Manager
	w    *watch
	lib  *fakeLib
	logs *bytes.Buffer
	up   int64 // the TV's uptime, ms
	wall time.Time
	snap tv.State // VLC's current snapshot
	done bool
}

func newScript(t *testing.T, s Session, streams *fakeStreams) *script {
	logs := &bytes.Buffer{}
	lib := &fakeLib{}
	m := &Manager{Lib: lib, Log: slog.New(slog.NewTextHandler(logs, nil))}
	if streams != nil {
		m.Streams = streams
	}
	start := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return start }
	s.Sent, s.Ticket, s.Started = title, "t1", start
	sc := &script{t: t, m: m, lib: lib, logs: logs, up: 1_000_000, wall: start}
	sc.w = m.track(s)
	return sc
}

// vlc sets VLC's snapshot: state, position (ms) at this moment.
func (sc *script) vlc(state int, pos int64) {
	speed := 1.0
	if state != 3 {
		speed = 0
	}
	sc.snap = tv.State{VLC: state, Title: title, Snap: pos, Position: pos, Updated: sc.up, Speed: speed}
}

// read advances both clocks by d and takes one reading.
func (sc *script) read(d time.Duration) {
	sc.t.Helper()
	if sc.done {
		sc.t.Fatal("read after the end")
	}
	sc.up += d.Milliseconds()
	sc.wall = sc.wall.Add(d)
	st := sc.snap
	st.Uptime = sc.up
	st.Position = st.At(sc.up)
	if st.VLC != 3 {
		st.Position = st.Snap
	}
	sc.done = sc.m.observe(sc.w, st, nil, sc.wall)
}

// play reads every 10 s for d.
func (sc *script) play(d time.Duration) {
	for range int(d / Every) {
		sc.read(Every)
	}
}

func TestShortSessionReportsNothing(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(90 * time.Second)
	sc.read(5 * time.Second) // still playing
	sc.vlc(1, 0)             // a Stop at 98 s
	sc.read(4 * time.Second)
	if !sc.done || sc.lib.events() != "" {
		t.Fatalf("done %v, reports %q", sc.done, sc.lib.events())
	}
	if !strings.Contains(sc.logs.String(), "nothing reported") || !strings.Contains(sc.logs.String(), "how=stopped") {
		t.Errorf("log: %s", sc.logs)
	}
}

func TestCheckpointsPauseStop(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1, Length: 3_600_000}, nil)
	sc.vlc(3, 600_000) // resumed at 10:00
	sc.read(3 * time.Second)
	sc.play(3 * time.Minute)
	pausedAt := sc.snap.At(sc.up + 4000)
	sc.up += 4000
	sc.vlc(2, pausedAt)
	sc.up -= 4000
	sc.read(Every)
	sc.read(Every) // still paused: no second pause report
	sc.vlc(3, pausedAt)
	sc.play(time.Minute)
	stop := sc.up + 2500 // a Stop between readings: the stamp says when
	sc.up = stop
	sc.vlc(1, 0)
	sc.up -= 2500
	sc.read(Every)
	// Seen at 10:03. Checkpoints from 2:00 of playing on, every 30 s of it; the reading that finds
	// it playing again after a pause does not count its interval (a few seconds lost, never added).
	want := "checkpoint@723/3600 checkpoint@753/3600 checkpoint@783/3600 pause@787/3600 " +
		"checkpoint@827/3600 stop@849.5/3600"
	if got := sc.lib.events(); got != want {
		t.Errorf("reports\n got %s\nwant %s", got, want)
	}
}

func TestNaturalEndWithTheLength(t *testing.T) {
	streams := &fakeStreams{}
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1, Next: "S01E03", Autoplay: 3}, streams)
	ended := make(chan Session, 1)
	sc.m.OnEnded = func(s Session) { ended <- s }
	sc.vlc(3, 3_400_000)
	sc.read(3 * time.Second)
	streams.info = relay.Info{Length: 3_602_730} // VLC fetched the HLS playlist
	sc.play(3 * time.Minute)
	if sc.w.next(sc.wall) != Near {
		t.Error("not reading faster near the end")
	}
	for sc.snap.At(sc.up+Near.Milliseconds()) < 3_602_730 {
		sc.read(Near)
	}
	sc.up += 700
	sc.vlc(1, 0)
	sc.up -= 700
	sc.read(Near)
	if !sc.done {
		t.Fatal("not ended")
	}
	events := sc.lib.events()
	if !strings.HasSuffix(events, "ended@3602.73/3602.73") {
		t.Errorf("reports %s", events)
	}
	select {
	case s := <-ended:
		if s.Next != "S01E03" || s.Autoplay != 3 {
			t.Errorf("autoplay got %+v", s)
		}
	case <-time.After(time.Second):
		t.Error("no autoplay")
	}
	if st, _ := sc.m.Status(); st.Running || st.End != Ended || st.Length != 3_602_730 {
		t.Errorf("status %+v", st)
	}
}

func TestEndWithoutLengthByEOF(t *testing.T) {
	streams := &fakeStreams{}
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 0}, streams)
	sc.vlc(3, 4_000_000)
	sc.read(3 * time.Second)
	sc.play(150 * time.Second)
	streams.info = relay.Info{EOF: true}
	sc.up += 1000
	sc.vlc(1, 0)
	sc.up -= 1000
	sc.read(Every)
	if got := sc.lib.events(); !strings.HasSuffix(got, "ended@4154/4154") {
		t.Errorf("reports %s", got)
	}
}

func TestStopAskedIsNeverAnEnd(t *testing.T) {
	streams := &fakeStreams{info: relay.Info{EOF: true}}
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 0, Next: "S01E02", Autoplay: 3}, streams)
	sc.m.OnEnded = func(Session) { t.Error("autoplay after a Stop") }
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(150 * time.Second)
	sc.m.StopAsked()
	sc.vlc(1, 0)
	sc.read(Every)
	if got := sc.lib.events(); !strings.HasSuffix(got, "/0") || !strings.Contains(got, "stop@") {
		t.Errorf("reports %s", got)
	}
	time.Sleep(10 * time.Millisecond)
}

func TestOtherTitleEndsIt(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(3 * time.Minute)
	sc.vlc(3, 0)
	sc.snap.Title = "something from VLC's own menu"
	sc.read(Every)
	if st, _ := sc.m.Status(); st.End != Other || !strings.Contains(sc.lib.events(), "stop@") {
		t.Errorf("status %+v, reports %s", st, sc.lib.events())
	}
}

func TestNeverStarted(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.vlc(1, 0) // the last play's session lingers, same title, stopped
	for !sc.done {
		sc.read(Every)
	}
	if st, _ := sc.m.Status(); st.End != NeverStarted || sc.lib.events() != "" {
		t.Errorf("status %+v, reports %s", st, sc.lib.events())
	}
}

// A play VLC never shows says why, from what the relay saw of its stream.
func TestNeverStartedSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		info relay.Info
		want Unplayed
	}{
		"nothing fetched":   {relay.Info{}, Unplayed{}},
		"another address":   {relay.Info{RefusedFrom: "192.168.1.77"}, Unplayed{RefusedFrom: "192.168.1.77"}},
		"fetched, unplayed": {relay.Info{Fetched: true}, Unplayed{Fetched: true}},
	} {
		sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, &fakeStreams{info: tc.info})
		for !sc.done {
			sc.read(Every)
		}
		st, _ := sc.m.Status()
		if st.End != NeverStarted || st.Unplayed == nil || *st.Unplayed != tc.want {
			t.Errorf("%s: %+v, unplayed %+v", name, st, st.Unplayed)
		}
	}
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, &fakeStreams{})
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.vlc(1, 0)
	sc.read(Every)
	if st, _ := sc.m.Status(); st.Unplayed != nil {
		t.Errorf("a play that started has %+v", st.Unplayed)
	}
}

func TestLost(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(3 * time.Minute)
	for i := 0; !sc.m.observe(sc.w, tv.State{}, errors.New("asleep"), sc.wall.Add(time.Duration(i)*time.Minute)); i++ {
	}
	if st, _ := sc.m.Status(); st.End != Lost || !strings.Contains(sc.lib.events(), "stop@") {
		t.Errorf("status %+v, reports %s", st, sc.lib.events())
	}
}

func TestDryRun(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.m.DryRun = true
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(3 * time.Minute)
	if sc.lib.events() != "" || !strings.Contains(sc.logs.String(), "dry run, progress not sent") {
		t.Errorf("reports %q, log %s", sc.lib.events(), sc.logs)
	}
	// the dry-run TV is not read: the session is not followed
	sc2 := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	if !sc2.m.observe(sc2.w, tv.State{DryRun: true}, nil, sc2.wall) {
		t.Error("followed a dry-run TV")
	}
}

func TestReplace(t *testing.T) {
	lib := &fakeLib{}
	tvf := &fakeTV{st: tv.State{VLC: 3, Title: title, Position: 900_000}}
	m := &Manager{TV: tvf, Lib: lib, Log: slog.New(slog.DiscardHandler), first: time.Hour}
	w := m.track(Session{Media: "ec8ca9a3384b", File: 1, Sent: title})
	w.seen, w.played = true, 5*time.Minute
	go m.run(w)
	m.Replace(context.Background())
	<-w.done
	if got := lib.events(); got != "stop@900/0" {
		t.Errorf("reports %s", got)
	}
	if st, _ := m.Status(); st.Running || st.End != Replaced {
		t.Errorf("status %+v", st)
	}
	m.Replace(context.Background()) // nothing followed: nothing happens
}

// A subtitle switch is the same session on a new ticket: the re-buffer is not an end, the
// checkpoints count on, and the end (and the autoplay after it) carries the new language.
func TestSwitchGoesOn(t *testing.T) {
	streams := &fakeStreams{}
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1, Next: "S01E03", Autoplay: 3, Length: 3_600_000}, streams)
	sc.m.now = func() time.Time { return sc.wall }
	ended := make(chan Session, 1)
	sc.m.OnEnded = func(s Session) { ended <- s }
	sc.vlc(3, 3_300_000)
	sc.read(3 * time.Second)
	sc.play(3 * time.Minute)
	if !sc.m.Switch("t2", "en", "English", true) {
		t.Fatal("no session to switch")
	}
	at := sc.snap.At(sc.up)
	sc.vlc(1, 0) // VLC between the two tickets
	sc.read(2 * time.Second)
	sc.vlc(6, at)
	sc.read(2 * time.Second)
	if sc.done {
		t.Fatal("the switch ended the session")
	}
	sc.vlc(3, at)
	for sc.snap.At(sc.up+Near.Milliseconds()) < 3_600_000 {
		sc.read(Near)
	}
	sc.up += 500
	sc.vlc(1, 0)
	sc.up -= 500
	sc.read(Near)
	if !sc.done || !strings.HasSuffix(sc.lib.events(), "ended@3600/3600") || strings.Contains(sc.lib.events(), "stop@") {
		t.Fatalf("done %v, reports %s", sc.done, sc.lib.events())
	}
	select {
	case s := <-ended:
		if s.Lang != "en" || !s.SubOn || s.Ticket != "t2" {
			t.Errorf("autoplay got %+v", s)
		}
	case <-time.After(time.Second):
		t.Error("no autoplay")
	}
	if st, _ := sc.m.Status(); st.Ticket != "t2" || st.Lang != "en" || st.End != Ended {
		t.Errorf("status %+v", st)
	}
}

func TestSwitchWaitIsShort(t *testing.T) {
	sc := newScript(t, Session{Media: "ec8ca9a3384b", File: 1}, nil)
	sc.m.now = func() time.Time { return sc.wall }
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.m.Switch("t2", "", "", false)
	sc.vlc(1, 0) // a real Stop right after it
	sc.read(Every)
	if sc.done {
		t.Fatal("ended within SwitchWait")
	}
	sc.read(Every)
	if st, _ := sc.m.Status(); !sc.done || st.End != Stopped {
		t.Errorf("done %v, status %+v", sc.done, st)
	}
	m := &Manager{Log: slog.New(slog.DiscardHandler)}
	if m.Switch("t", "en", "English", true) {
		t.Error("switched with no session")
	}
}

func TestLiveReportsNothing(t *testing.T) {
	sc := newScript(t, Session{Title: "Das Erste", Label: "Live", Live: true}, nil)
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(10 * time.Minute)
	sc.vlc(1, 0)
	sc.read(Every)
	if got := sc.lib.events(); got != "" {
		t.Errorf("a live session reported %q", got)
	}
	if strings.Contains(sc.logs.String(), "played under 2 minutes") {
		t.Error("live logged as too short")
	}
}

func TestWebVideoReportsNothing(t *testing.T) {
	sc := newScript(t, Session{Title: "A Test Film", Label: "YouTube", Web: true, Length: 20 * 60 * 1000}, nil)
	sc.vlc(3, 0)
	sc.read(3 * time.Second)
	sc.play(10 * time.Minute)
	sc.vlc(1, 0)
	sc.read(Every)
	if got := sc.lib.events(); got != "" {
		t.Errorf("a web video reported %q", got)
	}
	if st, ok := sc.m.Status(); !ok || !st.Web || st.Running {
		t.Errorf("status %+v %v", st, ok)
	}
}
