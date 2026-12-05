// Package tv drives the TV over ADB: start VLC with a stream URL, and stop it. Every action is
// one a person asked for on the page, and every one is logged with the command and the answer.
//
// `adb shell` hands its arguments to the TV's shell as one line, which splits them again, so
// every argument is single-quoted here (a title with spaces arrives cut short otherwise). The
// intent and its extras are VLC for Android's (tested with VLC 3.7.1 on Fire OS 8).
//
// A subtitle reaches VLC only as a file on the TV (`subtitles_location` is a path, not a URL), so
// Push puts it into SubDir first: VLC reads a world-readable file there, SELinux lets it, and a
// new URL with the extra switches the subtitle in place.
package tv

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner runs a program and returns its combined output (exec in production, a fake in tests).
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// TV is the TV tvcast drives. ADB, Addr, Component and DryRun are set when it is made and
// changed with Set afterwards (the settings page), never written directly while it is in use.
type TV struct {
	ADB       string // the adb binary
	Addr      string // the TV, host:port
	Component string // VLC's player activity
	DryRun    bool   // log, do not run
	Log       *slog.Logger
	Run       Runner // nil: exec

	mu    sync.RWMutex // guards the four above against Set
	cache stateCache
}

// Conf is what the settings page can change while tvcast runs.
type Conf struct {
	ADB       string
	Addr      string
	Component string
	DryRun    bool
}

// Set changes the TV's settings; the cached state is dropped, it may be another TV.
func (t *TV) Set(c Conf) {
	t.mu.Lock()
	t.ADB, t.Addr, t.Component, t.DryRun = c.ADB, c.Addr, c.Component, c.DryRun
	t.mu.Unlock()
	t.forget()
}

// conf is the current settings.
func (t *TV) conf() Conf {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return Conf{ADB: t.ADB, Addr: t.Addr, Component: t.Component, DryRun: t.DryRun}
}

// Quote makes s one word for the TV's shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// PlayCommand is the shell line that starts VLC on url. position is in milliseconds, 0 = start;
// sub is a subtitle file on the TV (Push's path), "" = none.
func PlayCommand(component, url, mime, title string, position int64, sub string) string {
	parts := []string{"am", "start", "-a", "android.intent.action.VIEW",
		"-d", Quote(url), "-t", Quote(mime), "-n", Quote(component)}
	if title != "" {
		parts = append(parts, "--es", "title", Quote(title))
	}
	if position > 0 {
		parts = append(parts, "--el", "position", strconv.FormatInt(position, 10))
	}
	if sub != "" {
		parts = append(parts, "--es", "subtitles_location", Quote(sub))
	}
	return strings.Join(parts, " ")
}

// Play wakes the TV and starts VLC on url, with the subtitle file sub ("" = none). In standby the
// TV still answers ADB and VLC starts, but the screen stays dark; WAKEUP does nothing
// to a TV that is on. Sent while VLC plays another URL, it switches in place.
func (t *TV) Play(ctx context.Context, url, mime, title string, position int64, sub string) error {
	return t.shell(ctx, "play", "input keyevent WAKEUP; "+PlayCommand(t.conf().Component, url, mime, title, position, sub))
}

// SubDir is where subtitle files go on the TV: adb's own scratch space. Others may traverse it
// (711), so VLC opens a file there by its exact path; nothing else changes on the TV for it.
const SubDir = "/data/local/tmp/tvcast"

// cleanLine empties SubDir; a fixed line, nothing from the page in it.
const cleanLine = "rm -f " + SubDir + "/*"

var subName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}\.(vtt|srt)$`)

// Push puts a subtitle file on the TV as SubDir/name and returns its path there. The folder is
// emptied first, so at most one file is left on the TV. In a dry run it is logged, not pushed.
func (t *TV) Push(ctx context.Context, data []byte, name string) (string, error) {
	if !subName.MatchString(name) {
		return "", errors.New("bad subtitle file name: " + name)
	}
	path := SubDir + "/" + name
	t.Log.Info("tv: push", "tv", t.conf().Addr, "path", path, "bytes", len(data), "dry_run", t.conf().DryRun)
	if t.conf().DryRun {
		return path, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := t.shell(ctx, "push: prepare", "mkdir -p "+SubDir+" && chmod 711 "+SubDir+" && "+cleanLine); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp("", "tvcast-*.sub")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	out, err := t.exec(ctx, "-s", t.conf().Addr, "push", tmp.Name(), path)
	answer := strings.TrimSpace(string(out))
	t.Log.Info("tv: push answered", "tv", t.conf().Addr, "answer", answer, "err", err)
	if err == nil && !strings.Contains(answer, "pushed") {
		err = errors.New("adb push did not say it pushed")
	}
	if err != nil {
		return "", fmt.Errorf("push on the TV: %s", firstLine(answer, err))
	}
	if err := t.shell(ctx, "push: chmod", "chmod 644 "+Quote(path)); err != nil {
		return "", err
	}
	return path, nil
}

// Clean empties SubDir: after a Stop, and before a play without a subtitle.
func (t *TV) Clean(ctx context.Context) error {
	return t.shell(ctx, "clean", cleanLine)
}

// Stop stops what VLC plays; VLC closes and the TV shows its launcher.
func (t *TV) Stop(ctx context.Context) error {
	return t.shell(ctx, "stop", "input keyevent MEDIA_STOP")
}

// shell runs an action on the TV, logged with its command and answer.
func (t *TV) shell(ctx context.Context, action, line string) error {
	t.Log.Info("tv: "+action, "tv", t.conf().Addr, "cmd", line, "dry_run", t.conf().DryRun)
	if t.conf().DryRun {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := t.run(ctx, line)
	if errors.Is(err, errConnect) {
		t.Log.Warn("tv: adb connect failed", "tv", t.conf().Addr, "err", err)
		return err
	}
	answer := strings.TrimSpace(out)
	t.Log.Info("tv: "+action+" answered", "tv", t.conf().Addr, "answer", answer, "err", err)
	if err == nil && strings.Contains(answer, "Error:") { // am start reports failures on stdout
		err = errors.New("the TV refused it")
	}
	if err != nil {
		return fmt.Errorf("%s on the TV: %s", action, firstLine(answer, err))
	}
	return nil
}

var errConnect = errors.New("the TV does not answer ADB")

// run connects and runs line in the TV's shell, returning its output. `adb connect` is cheap when
// already connected and brings the TV back after a restart of either side.
func (t *TV) run(ctx context.Context, line string) (string, error) {
	if t.conf().Addr == "" {
		return "", ErrNoTV
	}
	out, err := t.exec(ctx, "connect", t.conf().Addr)
	answer := strings.TrimSpace(string(out))
	if err != nil || !strings.Contains(answer, "connected to") {
		return "", fmt.Errorf("%w at %s (asleep, ADB off, or the key not accepted): %s", errConnect, t.conf().Addr, firstLine(answer, err))
	}
	out, err = t.exec(ctx, "-s", t.conf().Addr, "shell", line)
	return string(out), err
}

// exec runs adb with args.
func (t *TV) exec(ctx context.Context, args ...string) ([]byte, error) {
	run := t.Run
	if run == nil {
		run = execRunner
	}
	return run(ctx, t.conf().ADB, args...)
}

func firstLine(answer string, err error) string {
	for _, l := range strings.Split(answer, "\n") {
		if l = strings.TrimSpace(l); strings.Contains(l, "Error") || strings.Contains(l, "failed") || strings.Contains(l, "unauthorized") {
			return l
		}
	}
	if err != nil {
		return err.Error()
	}
	l, _, _ := strings.Cut(answer, "\n")
	return l
}
