package tv

// Why the TV does not do what was asked, named, with what the person at the TV does about it.
// adb's answers, measured with adb 1.0.41 against a Fire TV (Fire OS 8):
//   - no TV at the address (off at the mains, a wrong address on the network): "failed to
//     connect to '<tv>': No route to host" after about 3 s; an address on another network:
//     "Connection timed out" after more than 2 minutes, so tvcast's own time limit ends it first;
//   - the port closed (ADB debugging off): "failed to connect to '<tv>': Connection refused";
//   - the key not accepted: "failed to authenticate to <tv>" on connect, or "error: device
//     unauthorized." on the shell;
//   - a connection gone stale: "error: device offline";
//   - VLC not installed: am start's "Error type 3", then "Error: Activity class {…} does not
//     exist.", exit status 0;
//   - adb not installed: exec's "executable file not found".
// In standby the TV still answers ADB, so standby is not one of them.

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"strings"
)

// Cause is one reason the TV does not do what was asked.
type Cause string

const (
	Unreachable Cause = "unreachable" // nothing answers at the TV's address
	ADBOff      Cause = "adb-off"     // the TV refuses the connection: ADB debugging is off
	KeyRefused  Cause = "key"         // the TV has not accepted this machine's key
	Offline     Cause = "offline"     // adb's connection to the TV hangs
	NoVLC       Cause = "no-vlc"      // VLC's player is not on the TV
	NoADB       Cause = "no-adb"      // adb does not run on this machine
)

// Problem is a named cause: a short title and the steps that fix it. It is the error the TV's
// actions return for these causes; Detail keeps adb's own line for the log and the page.
type Problem struct {
	Cause  Cause
	Title  string
	Steps  []string
	Detail string // adb's answer, or what ended it
}

func (p *Problem) Error() string {
	if p.Detail == "" {
		return p.Title
	}
	return p.Title + " (" + p.Detail + ")"
}

// Line is the problem in one line: its title and its first step.
func (p *Problem) Line() string {
	if len(p.Steps) == 0 {
		return p.Title + "."
	}
	return p.Title + ". " + p.Steps[0]
}

// problems are the titles and steps, the same on every page and in Verify.
var problems = map[Cause]Problem{
	Unreachable: {Title: "The TV does not answer", Steps: []string{
		"Is the TV switched on (standby is fine, off at the mains is not)?",
		"Is it on the same network as tvcast?",
		"Is the TV's address in Settings still right? A fixed address for the TV in your router keeps it right.",
	}},
	ADBOff: {Title: "ADB debugging is off on the TV", Steps: []string{
		"On the TV: Settings → My Fire TV → Developer options → ADB debugging: On (Android TV: USB debugging).",
		"After a system update the developer options may be hidden again: My Fire TV → About, select the device name with OK 7 times, then switch ADB debugging on.",
	}},
	KeyRefused: {Title: "The TV has not accepted tvcast's key", Steps: []string{
		"A prompt \"Allow USB debugging?\" may be waiting on the TV: tick \"Always allow from this computer\" and choose Allow.",
		"No prompt on the TV? Press Verify TV in Settings: it asks again.",
	}},
	Offline: {Title: "The connection to the TV hangs", Steps: []string{
		"tvcast tried once more and it still hangs: is the TV switched on and on the network?",
		"Switching the TV off and on again ends it.",
	}},
	NoVLC: {Title: "VLC is not installed on the TV", Steps: []string{
		"Install VLC from the TV's app store and open it once.",
		"Installed already? Check VLC's player in Settings.",
	}},
	NoADB: {Title: "adb does not run on the tvcast machine", Steps: []string{
		"On the machine tvcast runs on: install Android's platform tools (adb), or give adb's full path in Settings.",
	}},
}

// ProblemFor is cause's problem with adb's line detail; nil for a cause it does not know (the
// page's query is not trusted).
func ProblemFor(cause Cause, detail string) *Problem {
	p, ok := problems[cause]
	if !ok {
		return nil
	}
	p.Cause, p.Detail = cause, detail
	return &p
}

// Explain finds the problem in err; false when err names none of the causes.
func Explain(err error) (*Problem, bool) {
	var p *Problem
	if errors.As(err, &p) {
		return p, true
	}
	return nil, false
}

// classify names the cause in adb's answer and error; "" when it is none of them.
func classify(answer string, err error) Cause {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return NoADB
	}
	a := strings.ToLower(answer)
	if err != nil {
		a += "\n" + strings.ToLower(err.Error())
	}
	switch {
	case strings.Contains(a, "executable file not found"):
		return NoADB
	case strings.Contains(a, "connection refused"):
		return ADBOff
	case strings.Contains(a, "unauthorized"), strings.Contains(a, "failed to authenticate"):
		return KeyRefused
	case strings.Contains(a, "device offline"):
		return Offline
	case strings.Contains(a, "no route to host"), strings.Contains(a, "timed out"),
		strings.Contains(a, "host is unreachable"), strings.Contains(a, "network is unreachable"),
		strings.Contains(a, "host unreachable"), strings.Contains(a, "no such host"),
		strings.Contains(a, "cannot resolve host"):
		return Unreachable
	case strings.Contains(a, "activity class") && strings.Contains(a, "does not exist"):
		return NoVLC
	}
	return ""
}

// explain is the problem in an answer of adb, or nil. A command killed by its time limit with no
// answer of its own is a TV that did not answer in time.
func explain(ctx context.Context, answer string, err error) *Problem {
	if c := classify(answer, err); c != "" {
		return ProblemFor(c, firstLine(answer, err))
	}
	if err != nil && ctx.Err() != nil {
		return ProblemFor(Unreachable, "no answer in time")
	}
	return nil
}
