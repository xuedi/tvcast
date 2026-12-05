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
// two reads (get-state, pm path). Logged like every action. In a dry run nothing runs. A failure
// says its cause and what to do in the same words as the pages (problem.go); a key the TV has not
// accepted drops the connection, so the next Verify makes the TV ask again.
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

	fail := func(name string, p *Problem) check.Check {
		return check.Check{Name: name, Result: check.Fail, Text: p.Text()}
	}

	out, err := run("version")
	if err != nil {
		return append([]check.Check{fail("adb", ProblemFor(NoADB, fmt.Sprintf("%q: %s", c.ADB, firstLine(out, err))))},
			skipped("TV", "VLC")...)
	}
	first, _, _ := strings.Cut(out, "\n")
	checks := []check.Check{{Name: "adb", Result: check.Pass, Text: first}}

	out, err = run("connect", c.Addr)
	if err != nil || !strings.Contains(out, "connected to") || strings.Contains(out, "failed") {
		p := explain(ctx, out, err)
		if p == nil || p.Cause == NoVLC {
			p = ProblemFor(Unreachable, firstLine(out, err))
		}
		if p.Cause == KeyRefused {
			run("disconnect", c.Addr) // the next Verify connects anew, and the TV asks again
		}
		return append(checks, append([]check.Check{fail("TV", p)}, skipped("VLC")...)...)
	}
	state, err := run("-s", c.Addr, "get-state")
	if p := explain(ctx, state, err); p != nil && p.Cause != NoVLC {
		if p.Cause == KeyRefused {
			run("disconnect", c.Addr) // the next Verify connects anew, and the TV asks again
		}
		return append(checks, append([]check.Check{fail("TV", p)}, skipped("VLC")...)...)
	}
	if err != nil || state != "device" {
		return append(checks, append([]check.Check{{Name: "TV", Result: check.Fail, Text: "Connected, but the TV is " + firstLine(state, err) + "."}}, skipped("VLC")...)...)
	}
	checks = append(checks, check.Check{Name: "TV", Result: check.Pass, Text: "Connected to " + c.Addr + ", key accepted."})

	out, err = run("-s", c.Addr, "shell", "pm path "+Quote(pkg))
	if err != nil || !strings.HasPrefix(out, "package:") {
		return append(checks, fail("VLC", ProblemFor(NoVLC, pkg+" is not installed")))
	}
	return append(checks, check.Check{Name: "VLC", Result: check.Pass, Text: pkg + " is installed."})
}

// Text is the problem as one paragraph: its title, its steps, adb's line.
func (p *Problem) Text() string {
	s := p.Title + ". " + strings.Join(p.Steps, " ")
	if p.Detail != "" {
		s += " (" + p.Detail + ")"
	}
	return s
}

// ErrNoTV is the answer of every action while the TV's address is not set.
var ErrNoTV = errors.New("no TV is set: see Settings")
