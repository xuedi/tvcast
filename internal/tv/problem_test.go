package tv

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Each cause from adb's answers as measured (problem.go), through an action on the page.
func TestCauses(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []string
		want    Cause
	}{
		"no route":       {[]string{"failed to connect to 'tv:5555': No route to host"}, Unreachable},
		"timed out":      {[]string{"failed to connect to 'tv:5555': Connection timed out"}, Unreachable},
		"refused":        {[]string{"failed to connect to 'tv:5555': Connection refused"}, ADBOff},
		"authenticate":   {[]string{"failed to authenticate to tv:5555"}, KeyRefused},
		"unauthorized":   {[]string{"already connected to tv:5555", "ERR:error: device unauthorized.\nThis adb server's $ADB_VENDOR_KEYS is not set\nTry 'adb kill-server' if that seems wrong.\nOtherwise check for a confirmation dialog on your device."}, KeyRefused},
		"offline twice":  {[]string{"already connected to tv:5555", "ERR:error: device offline", "disconnected tv:5555", "connected to tv:5555", "ERR:error: device offline"}, Offline},
		"offline, gone":  {[]string{"already connected to tv:5555", "ERR:error: device offline", "disconnected tv:5555", "failed to connect to 'tv:5555': No route to host"}, Unreachable},
		"vlc missing":    {[]string{"connected to tv:5555", "Starting: Intent { act=android.intent.action.VIEW }\nError type 3\nError: Activity class {org.videolan.vlc/org.videolan.vlc.gui.video.VideoPlayerActivity} does not exist."}, NoVLC},
		"something else": {[]string{"failed to connect to 'tv:5555': Bad things"}, ""},
	} {
		var calls []call
		tv := &TV{ADB: "adb", Addr: "tv:5555", Component: "c", Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls, tc.answers...)}
		err := tv.Play(context.Background(), "u", "video/*", "T", 0, "")
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		p, ok := Explain(err)
		switch {
		case tc.want == "" && ok:
			t.Errorf("%s: named %s for an answer it does not know", name, p.Cause)
		case tc.want == "" && !strings.Contains(err.Error(), "Bad things"):
			t.Errorf("%s: adb's line lost: %v", name, err)
		case tc.want != "" && (!ok || p.Cause != tc.want):
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		case ok && (p.Title == "" || len(p.Steps) == 0 || p.Detail == "" || strings.HasPrefix(p.Detail, "Error type")):
			t.Errorf("%s: %+v lacks a title, steps or adb's line", name, p)
		}
		if len(calls) != len(tc.answers) {
			t.Errorf("%s: %d calls for %d answers: %v", name, len(calls), len(tc.answers), calls)
		}
	}
}

func TestOfflineReconnectsOnce(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: fakeRun(&calls, "already connected to tv:5555", "ERR:error: device offline", "disconnected tv:5555", "connected to tv:5555", "")}
	if err := tv.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls {
		got = append(got, strings.Join(c.args[1:], " "))
	}
	want := "connect tv:5555|-s tv:5555 shell input keyevent MEDIA_STOP|disconnect tv:5555|connect tv:5555|-s tv:5555 shell input keyevent MEDIA_STOP"
	if strings.Join(got, "|") != want {
		t.Errorf("calls\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
}

// A command on the TV that fails with words of its own is not a cause: only adb's lines count.
func TestTheTVsOwnOutputIsNoCause(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: fakeRun(&calls, "connected to tv:5555", "ERR:something timed out, connection refused")}
	err := tv.Clean(context.Background())
	if _, ok := Explain(err); ok || err == nil {
		t.Fatalf("got %v", err)
	}
}

func TestNoADB(t *testing.T) {
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return nil, &exec.Error{Name: "adb", Err: exec.ErrNotFound}
		}}
	if p, ok := Explain(tv.Stop(context.Background())); !ok || p.Cause != NoADB {
		t.Fatalf("got %v", p)
	}
	if _, err := tv.State(context.Background()); err == nil {
		t.Fatal("State: no error")
	} else if p, ok := Explain(err); !ok || p.Cause != NoADB {
		t.Fatalf("State: got %v", err)
	}
}

// A connect that never ends is ended by the action's time limit: a TV that does not answer.
func TestConnectTimeLimit(t *testing.T) {
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
			<-ctx.Done()
			return nil, errors.New("signal: killed")
		}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if p, ok := Explain(tv.Stop(ctx)); !ok || p.Cause != Unreachable {
		t.Fatalf("got %v", p)
	}
}

func TestProblemForUnknownCause(t *testing.T) {
	if ProblemFor("x", "") != nil {
		t.Error("a cause from nowhere")
	}
	for c := range problems {
		p := ProblemFor(c, "adb said")
		if p.Cause != c || p.Line() == "" || !strings.Contains(p.Text(), "adb said") {
			t.Errorf("%s: %+v", c, p)
		}
	}
}
