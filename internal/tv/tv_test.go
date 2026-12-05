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

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"a b":      "'a b'",
		"it's":     `'it'\''s'`,
		"$(rm -r)": "'$(rm -r)'",
	} {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlayCommand(t *testing.T) {
	got := PlayCommand("org.videolan.vlc/.gui.video.VideoPlayerActivity",
		"http://192.168.1.33:8096/s/t/api/media/abc/file/0", "video/*", "Rock'n Roll (1999)", 30000, "/data/local/tmp/tvcast/t1.vtt")
	want := "am start -a android.intent.action.VIEW -d 'http://192.168.1.33:8096/s/t/api/media/abc/file/0'" +
		" -t 'video/*' -n 'org.videolan.vlc/.gui.video.VideoPlayerActivity'" +
		` --es title 'Rock'\''n Roll (1999)' --el position 30000` +
		` --es subtitles_location '/data/local/tmp/tvcast/t1.vtt'`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(PlayCommand("c", "u", "m", "", 0, ""), "--e") {
		t.Error("extras without a title or position")
	}
}

type call struct{ args []string }

func fakeRun(calls *[]call, answers ...string) Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, call{append([]string{name}, args...)})
		a := answers[0]
		answers = answers[1:]
		if out, ok := strings.CutPrefix(a, "ERR:"); ok { // adb's exit status 1
			return []byte(out), errors.New("exit status 1")
		}
		return []byte(a), nil
	}
}

func TestPlayRunsADB(t *testing.T) {
	var calls []call
	var logs bytes.Buffer
	tv := &TV{ADB: "adb", Addr: "tv:5555", Component: "c", Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Run: fakeRun(&calls, "already connected to tv:5555", "Starting: Intent { ... }")}
	if err := tv.Play(context.Background(), "http://x/s/t", "video/*", "A", 0, ""); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || strings.Join(calls[0].args, " ") != "adb connect tv:5555" ||
		strings.Join(calls[1].args[:4], " ") != "adb -s tv:5555 shell" || !strings.HasPrefix(calls[1].args[4], "input keyevent WAKEUP; am start") {
		t.Fatalf("calls %v", calls)
	}
	if !strings.Contains(logs.String(), "am start") || !strings.Contains(logs.String(), "Starting: Intent") {
		t.Errorf("not logged: %s", logs.String())
	}
}

func TestErrors(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: fakeRun(&calls, "failed to connect to 'tv:5555': Connection refused")}
	err := tv.Stop(context.Background())
	if p, ok := Explain(err); !ok || p.Cause != ADBOff || !strings.Contains(err.Error(), "Connection refused") {
		t.Fatalf("got %v", err)
	}
	tv.Run = fakeRun(&calls, "connected to tv:5555", "Starting: Intent\nError: Activity class does not exist.")
	if err := tv.Play(context.Background(), "u", "m", "", 0, ""); err == nil || !strings.Contains(err.Error(), "Activity class does not exist") {
		t.Fatalf("got %v", err)
	}
	tv.Run = fakeRun(&calls, "connected to tv:5555", "Starting: Intent\nError: Activity not started, unknown error code -91")
	if err := tv.Play(context.Background(), "u", "m", "", 0, ""); err == nil || !strings.Contains(err.Error(), "Activity not started") {
		t.Fatalf("got %v", err)
	} else if _, ok := Explain(err); ok {
		t.Errorf("an unknown refusal named a cause: %v", err)
	}
}

func TestDryRunRunsNothing(t *testing.T) {
	tv := &TV{DryRun: true, Log: slog.New(slog.DiscardHandler),
		Run: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("ran") }}
	if err := tv.Play(context.Background(), "u", "m", "t", 0, ""); err != nil {
		t.Fatal(err)
	}
}

func TestPush(t *testing.T) {
	var calls []call
	var pushed []byte
	run := fakeRun(&calls, "connected to tv:5555", "", "/tmp/x: 1 file pushed, 0 skipped.", "connected to tv:5555", "")
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if len(args) > 2 && args[2] == "push" {
				pushed, _ = os.ReadFile(args[3])
			}
			return run(ctx, name, args...)
		}}
	path, err := tv.Push(context.Background(), []byte("WEBVTT\n"), "abc123.vtt")
	if err != nil || path != "/data/local/tmp/tvcast/abc123.vtt" {
		t.Fatalf("got %q, %v", path, err)
	}
	var lines []string
	for _, c := range calls {
		lines = append(lines, strings.Join(c.args, " "))
	}
	if len(calls) != 5 || lines[1] != "adb -s tv:5555 shell mkdir -p /data/local/tmp/tvcast && chmod 711 /data/local/tmp/tvcast && rm -f /data/local/tmp/tvcast/*" ||
		!strings.HasSuffix(lines[2], " /data/local/tmp/tvcast/abc123.vtt") ||
		lines[4] != "adb -s tv:5555 shell chmod 644 '/data/local/tmp/tvcast/abc123.vtt'" {
		t.Fatalf("calls\n%s", strings.Join(lines, "\n"))
	}
	if string(pushed) != "WEBVTT\n" {
		t.Errorf("pushed %q", pushed)
	}
	if _, err := os.Stat(calls[2].args[4]); !os.IsNotExist(err) {
		t.Errorf("the temp file is left: %v", err)
	}
	for _, bad := range []string{"../x.vtt", "a b.vtt", "x.sh", ""} {
		if _, err := tv.Push(context.Background(), nil, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
}

func TestPushFailsAndClean(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler),
		Run: fakeRun(&calls, "connected to tv:5555", "", "adb: error: failed to copy", "connected to tv:5555", "")}
	if _, err := tv.Push(context.Background(), []byte("x"), "a.vtt"); err == nil || !strings.Contains(err.Error(), "failed to copy") {
		t.Fatalf("got %v", err)
	}
	if err := tv.Clean(context.Background()); err != nil || strings.Join(calls[4].args, " ") != "adb -s tv:5555 shell rm -f /data/local/tmp/tvcast/*" {
		t.Fatalf("clean: %v %v", err, calls)
	}
	dry := &TV{DryRun: true, Log: slog.New(slog.DiscardHandler),
		Run: func(context.Context, string, ...string) ([]byte, error) { t.Error("ran in a dry run"); return nil, nil }}
	if p, err := dry.Push(context.Background(), []byte("x"), "a.vtt"); err != nil || p != SubDir+"/a.vtt" {
		t.Errorf("dry run: %q %v", p, err)
	}
}
