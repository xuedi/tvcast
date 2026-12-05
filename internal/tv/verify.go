package tv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xuedi/tvcast/internal/check"
)

// Verify tries the settings c, which need not be the TV's own yet (the page checks a form before
// it is saved): adb runs, the TV takes the connection and has accepted this machine's key, and
// VLC's package is installed. It is what tvcast does before every action anyway (connect), plus
// two reads (get-state, pm path). Logged like every action. In a dry run nothing runs.
func (t *TV) Verify(ctx context.Context, c Conf) []check.Check {
	pkg, _, _ := strings.Cut(c.Component, "/")
	if c.DryRun {
		return []check.Check{{Name: "TV", Result: check.Info, Text: fmt.Sprintf(
			"Dry run: nothing is sent to the TV. Verify would run %s connect %s, get-state, and pm path %s.", c.ADB, c.Addr, pkg)}}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	run := func(args ...string) (string, error) {
		r := t.Run
		if r == nil {
			r = execRunner
		}
		out, err := r(ctx, c.ADB, args...)
		answer := strings.TrimSpace(string(out))
		t.Log.Info("tv: verify", "adb", c.ADB, "args", strings.Join(args, " "), "answer", answer, "err", err)
		return answer, err
	}
	skipped := func(names ...string) []check.Check {
		var cs []check.Check
		for _, n := range names {
			cs = append(cs, check.Check{Name: n, Result: check.Info, Text: "Not tried: the step before failed."})
		}
		return cs
	}

	out, err := run("version")
	if err != nil {
		return append([]check.Check{{Name: "adb", Result: check.Fail, Text: fmt.Sprintf("adb does not run as %q: %s. Install Android's platform tools, or give the full path.", c.ADB, firstLine(out, err))}},
			skipped("TV", "VLC")...)
	}
	first, _, _ := strings.Cut(out, "\n")
	checks := []check.Check{{Name: "adb", Result: check.Pass, Text: first}}

	out, err = run("connect", c.Addr)
	if err != nil || !strings.Contains(out, "connected to") {
		return append(checks, append([]check.Check{{Name: "TV", Result: check.Fail, Text: fmt.Sprintf(
			"No answer from %s: ADB debugging off, a wrong address, or the TV asleep (%s).", c.Addr, firstLine(out, err))}},
			skipped("VLC")...)...)
	}
	state, err := run("-s", c.Addr, "get-state")
	switch {
	case strings.Contains(state, "unauthorized"):
		return append(checks, append([]check.Check{{Name: "TV", Result: check.Fail, Text: "Connected, but this machine's key is not accepted yet: " +
			"accept the prompt on the TV (tick \"Always allow\"), then verify again."}}, skipped("VLC")...)...)
	case err != nil || state != "device":
		return append(checks, append([]check.Check{{Name: "TV", Result: check.Fail, Text: "Connected, but the TV is " + firstLine(state, err) + "."}}, skipped("VLC")...)...)
	}
	checks = append(checks, check.Check{Name: "TV", Result: check.Pass, Text: "Connected to " + c.Addr + ", key accepted."})

	out, err = run("-s", c.Addr, "shell", "pm path "+Quote(pkg))
	if err != nil || !strings.HasPrefix(out, "package:") {
		return append(checks, check.Check{Name: "VLC", Result: check.Fail, Text: fmt.Sprintf("%s is not installed on the TV: install VLC from the TV's app store, and start it once.", pkg)})
	}
	return append(checks, check.Check{Name: "VLC", Result: check.Pass, Text: pkg + " is installed."})
}

// ErrNoTV is the answer of every action while the TV's address is not set.
var ErrNoTV = errors.New("no TV is set: see Settings")
