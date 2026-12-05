package tv

import (
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"testing"

	"github.com/xuedi/tvcast/internal/check"
)

func results(cs []check.Check) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(c.Name)
		b.WriteString("=")
		b.WriteString([]string{"pass", "fail", "info"}[c.Result])
		b.WriteString(" ")
	}
	return strings.TrimSpace(b.String())
}

func TestVerify(t *testing.T) {
	conf := Conf{ADB: "adb", Addr: "tv:5555", Component: "org.videolan.vlc/.A"}
	for name, tc := range map[string]struct {
		answers []string
		want    string
		text    string
	}{
		"all good": {[]string{"Android Debug Bridge version 1.0.41\nVersion 36", "already connected to tv:5555", "device", "package:/data/app/vlc/base.apk"},
			"adb=pass TV=pass VLC=pass", "key accepted"},
		"adb off": {[]string{"Android Debug Bridge", "failed to connect to 'tv:5555': Connection refused"},
			"adb=pass TV=fail VLC=info", "ADB debugging is off"},
		"no route": {[]string{"Android Debug Bridge", "failed to connect to 'tv:5555': No route to host"},
			"adb=pass TV=fail VLC=info", "The TV does not answer"},
		"something else": {[]string{"Android Debug Bridge", "failed to connect to 'tv:5555': Bad things"},
			"adb=pass TV=fail VLC=info", "(failed to connect to 'tv:5555': Bad things)"},
		"key not accepted on connect": {[]string{"Android Debug Bridge", "failed to authenticate to tv:5555", ""},
			"adb=pass TV=fail VLC=info", "Allow USB debugging?"},
		"key not accepted": {[]string{"Android Debug Bridge", "already connected to tv:5555", "ERR:error: device unauthorized.\nThis adb server's $ADB_VENDOR_KEYS is not set", ""},
			"adb=pass TV=fail VLC=info", "Allow USB debugging?"},
		"offline": {[]string{"Android Debug Bridge", "already connected to tv:5555", "ERR:error: device offline"},
			"adb=pass TV=fail VLC=info", "hangs"},
		"no vlc": {[]string{"Android Debug Bridge", "connected to tv:5555", "device", ""},
			"adb=pass TV=pass VLC=fail", "Install VLC from the TV's app store"},
	} {
		var calls []call
		tv := &TV{Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls, tc.answers...)}
		cs := tv.Verify(context.Background(), conf)
		if got := results(cs); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
		all := ""
		for _, c := range cs {
			all += c.Text + " "
		}
		if !strings.Contains(all, tc.text) {
			t.Errorf("%s: %q lacks %q", name, all, tc.text)
		}
		if len(calls) == 4 && tc.want == "adb=pass TV=pass VLC=pass" && strings.Join(calls[3].args, " ") != "adb -s tv:5555 shell pm path 'org.videolan.vlc'" {
			t.Errorf("%s: pm path call %v", name, calls[3].args)
		}
		if strings.HasPrefix(name, "key not accepted") && strings.Join(calls[len(calls)-1].args, " ") != "adb disconnect tv:5555" {
			t.Errorf("%s: the connection is kept, the TV does not ask again: %v", name, calls)
		}
	}
}

func TestVerifyWithoutADB(t *testing.T) {
	tv := &TV{Log: slog.New(slog.DiscardHandler), Run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &exec.Error{Name: "adb", Err: exec.ErrNotFound}
	}}
	cs := tv.Verify(context.Background(), Conf{ADB: "adb", Addr: "tv:5555", Component: "c/.A"})
	if results(cs) != "adb=fail TV=info VLC=info" || !strings.Contains(cs[0].Text, "install Android's platform tools") {
		t.Fatalf("%v", cs)
	}
}

func TestVerifyDryRunRunsNothing(t *testing.T) {
	var calls []call
	tv := &TV{Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls)}
	cs := tv.Verify(context.Background(), Conf{ADB: "adb", Addr: "tv:5555", Component: DefaultComponentForTest, DryRun: true})
	if len(calls) != 0 || len(cs) != 1 || cs[0].Result != check.Info {
		t.Fatalf("calls %v, checks %v", calls, cs)
	}
}

const DefaultComponentForTest = "org.videolan.vlc/.gui.video.VideoPlayerActivity"

func TestSetChangesTheTV(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "old:5555", Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls, "connected to new:5555", "")}
	tv.Set(Conf{ADB: "/opt/adb", Addr: "new:5555", Component: "c/.A"})
	if err := tv.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls[0].args, " ") != "/opt/adb connect new:5555" {
		t.Errorf("calls %v", calls)
	}
}

func TestNoAddressNoAction(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls)}
	if err := tv.Stop(context.Background()); err == nil || len(calls) != 0 {
		t.Fatalf("err %v, calls %v", err, calls)
	}
}

func TestSetVolume(t *testing.T) {
	var calls []call
	tv := &TV{ADB: "adb", Addr: "tv:5555", Log: slog.New(slog.DiscardHandler), Run: fakeRun(&calls, "connected to tv:5555", "", "connected to tv:5555", "")}
	if err := tv.SetVolume(context.Background(), 23); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls[1].args, " "); got != "adb -s tv:5555 shell cmd media_session volume --stream 3 --set 23 --show" {
		t.Errorf("call %q", got)
	}
	tv.SetVolume(context.Background(), 140)
	if got := calls[3].args[4]; !strings.Contains(got, "--set 100 ") {
		t.Errorf("not clamped: %q", got)
	}
	var none []call
	dry := &TV{ADB: "adb", Addr: "tv:5555", DryRun: true, Log: slog.New(slog.DiscardHandler), Run: fakeRun(&none)}
	if err := dry.SetVolume(context.Background(), 5); err != nil || len(none) != 0 {
		t.Errorf("dry run ran %v (%v)", none, err)
	}
}
