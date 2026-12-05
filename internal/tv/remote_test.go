package tv

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

const audio = `- STREAM_MUSIC:
   Muted: false
   Muted Internally: false
   Min: 0
   Max: 100
   streamVolume:16
`

// stateOut is a captured `dumpsys media_session` (testdata, from a Fire TV with VLC 3.7.1) with an
// uptime and an audio block, as StateLine prints them.
func stateOut(t *testing.T, file, uptime, audio string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n@@\n" + uptime + "\n@@\n" + audio
}

func TestParseState(t *testing.T) {
	for _, c := range []struct {
		file, uptime string
		want         State
	}{
		// state=3, position=0, speed=1.0, updated=44994805: 5.795 s later
		{"media_session_playing.txt", "45000.60 26621.02", State{VLC: 3, Title: "Night of the Living Dead", Position: 5795, Volume: 16}},
		// paused: speed 0, the position does not move
		{"media_session_paused.txt", "46000.00 1.00", State{VLC: 2, Title: "Harbour Watch S01E20", Volume: 16}},
		{"media_session_stopped.txt", "46000.00 1.00", State{VLC: 1, Title: "Harbour Watch S01E20", Volume: 16}},
		{"media_session_none.txt", "46000.00 1.00", State{Volume: 16}},
	} {
		got := ParseState(stateOut(t, c.file, c.uptime, audio))
		if got.Uptime <= 0 {
			t.Errorf("%s: no uptime", c.file)
		}
		got.Snap, got.Updated, got.Speed, got.Uptime = 0, 0, 0, 0 // checked in TestEndPosition
		if c.file == "media_session_paused.txt" || c.file == "media_session_stopped.txt" {
			c.want.Position = got.Position // a snapshot; checked below
		}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.file, got, c.want)
		}
	}
	if got := ParseState(stateOut(t, "media_session_paused.txt", "99999.0 1.0", audio)); got.Position <= 0 || got.Position > 10*60*1000 {
		t.Errorf("paused position %d moved or is missing", got.Position)
	}
	if got := ParseState(stateOut(t, "media_session_none.txt", "1.0 1.0", strings.Replace(audio, "Muted: false", "Muted: true", 1))); !got.Muted {
		t.Error("mute not read")
	}
	if got := ParseState("garbage"); got != (State{}) {
		t.Errorf("garbage gave %+v", got)
	}
}

func TestEndPosition(t *testing.T) {
	playing := ParseState(stateOut(t, "media_session_playing.txt", "45000.60 1.0", audio))
	if playing.Snap != 0 || playing.Updated != 44994805 || playing.Speed != 1 || playing.Uptime != 45000600 {
		t.Fatalf("snapshot %+v", playing)
	}
	// A natural end of an episode on the TV: the last playing snapshot, then state 1.
	last := State{VLC: 3, Snap: 3565736, Updated: 47198084, Speed: 1, Uptime: 47235200}
	end := State{VLC: 1, Updated: 47235779, Speed: 1, Uptime: 47236740}
	if got := EndPosition(last, end); got != 3603431 {
		t.Errorf("end position %d, want 3603431", got)
	}
	// VLC gone: no stamp, the reading's time
	if got := EndPosition(last, State{Uptime: 47200084}); got != 3567736 {
		t.Errorf("gone: %d", got)
	}
	// paused: the snapshot
	if got := EndPosition(State{VLC: 2, Snap: 1000, Updated: 5, Uptime: 10}, end); got != 1000 {
		t.Errorf("paused: %d", got)
	}
}

func TestParseTitleWithCommas(t *testing.T) {
	out := "    VLC org.videolan.vlc/VLC (userId=0)\n      package=org.videolan.vlc\n" +
		"      state=PlaybackState {state=3, position=1000, buffered position=0, speed=1.0, updated=0, actions=1}\n" +
		"      metadata: size=8, description=Me, Myself, and I, null, null\n"
	if got := ParseState(out); got.Title != "Me, Myself, and I" || got.Position != 1000 {
		t.Errorf("got %+v", got)
	}
}

func remoteTV(calls *[]call, logs *bytes.Buffer, answers ...string) *TV {
	return &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.NewTextHandler(logs, nil)), Run: fakeRun(calls, answers...)}
}

func TestKeyGuard(t *testing.T) {
	playing := stateOut(t, "media_session_playing.txt", "45000.60 1.0", audio)
	stopped := stateOut(t, "media_session_stopped.txt", "45000.60 1.0", audio)

	// playing: one read, then the key
	var calls []call
	var logs bytes.Buffer
	tv := remoteTV(&calls, &logs, "connected to tv:5555", playing, "connected to tv:5555", "")
	if err := tv.Key(context.Background(), "fwd30"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 4 || calls[1].args[4] != StateLine ||
		calls[3].args[4] != "input keyevent MEDIA_FAST_FORWARD MEDIA_FAST_FORWARD MEDIA_FAST_FORWARD" {
		t.Fatalf("calls %v", calls)
	}
	if !strings.Contains(logs.String(), "tv: key fwd30") {
		t.Errorf("not logged: %s", logs.String())
	}

	// stopped: the read only, no key
	calls = nil
	tv = remoteTV(&calls, &logs, "connected to tv:5555", stopped)
	if err := tv.Key(context.Background(), "playpause"); !errors.Is(err, ErrNothingPlaying) {
		t.Fatalf("err %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("a key was sent: %v", calls)
	}

	// volume needs no VLC: no read
	calls = nil
	tv = remoteTV(&calls, &logs, "connected to tv:5555", "")
	if err := tv.Key(context.Background(), "volup"); err != nil || len(calls) != 2 || calls[1].args[4] != "input keyevent VOLUME_UP" {
		t.Fatalf("err %v, calls %v", err, calls)
	}

	// unknown names never reach the TV
	calls = nil
	if err := tv.Key(context.Background(), "KEYCODE_POWER"); err == nil || len(calls) != 0 {
		t.Fatalf("err %v, calls %v", err, calls)
	}
}

func TestKeyDryRun(t *testing.T) {
	var calls []call
	var logs bytes.Buffer
	tv := remoteTV(&calls, &logs)
	tv.DryRun = true
	if err := tv.Key(context.Background(), "back300"); err != nil || len(calls) != 0 {
		t.Fatalf("err %v, calls %v", err, calls)
	}
	if !strings.Contains(logs.String(), "MEDIA_REWIND") {
		t.Errorf("dry run did not log the command: %s", logs.String())
	}
	if st, err := tv.State(context.Background()); err != nil || !st.DryRun {
		t.Fatalf("dry-run state %+v %v", st, err)
	}
}

func TestStateCache(t *testing.T) {
	var calls []call
	var logs bytes.Buffer
	out := stateOut(t, "media_session_playing.txt", "45000.60 1.0", audio)
	tv := remoteTV(&calls, &logs, "connected to tv:5555", out, "connected to tv:5555", out)
	for range 3 {
		if st, err := tv.State(context.Background()); err != nil || !st.Playing() {
			t.Fatalf("%+v %v", st, err)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("not cached: %d calls", len(calls))
	}
	tv.forget()
	tv.State(context.Background())
	if len(calls) != 4 {
		t.Fatalf("forget did not drop the cache: %d calls", len(calls))
	}
}

func TestStateFailureLoggedOnce(t *testing.T) {
	var calls []call
	var logs bytes.Buffer
	tv := remoteTV(&calls, &logs, "failed to connect", "failed to connect")
	tv.State(context.Background())
	tv.forget()
	if _, err := tv.State(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if n := strings.Count(logs.String(), "reading the state failed"); n != 1 {
		t.Errorf("logged %d times", n)
	}
}
