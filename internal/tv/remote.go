package tv

// The remote: a fixed list of key events, and the state VLC reports. Measured with VLC 3.7.1 on
// Fire OS 8:
//   - VLC's media session: state 3 playing, 2 paused, 1 stopped; `position` is a snapshot taken at
//     `updated` (ms of the TV's elapsed realtime, the clock of /proc/uptime), so the live position
//     is position + (uptime - updated) * speed.
//   - MEDIA_FAST_FORWARD / MEDIA_REWIND jump 10 s; several in one `input keyevent` call add up.
//   - With nothing playing, VLC is still the last media-button receiver: a media key would reach
//     VLC and could start its last stream. Media keys are therefore sent only while VLC plays or
//     is paused.
//   - Volume: `dumpsys audio`, STREAM_MUSIC, 0-100; one key is one step, like the remote's.
//   - `input keyevent` starts a Java program on the TV for every call: 1-2 s per volume key.
//     `cmd media_session volume` is one call into the media service (a read takes 60-80 ms), so SetVolume sets the value the page counted to in one go.

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNothingPlaying is the guard's answer: VLC neither plays nor is paused, so no media key is sent.
var ErrNothingPlaying = errors.New("nothing is playing in VLC")

type key struct {
	events string // the arguments of `input keyevent`
	media  bool   // goes to VLC: only sent while it plays or is paused
}

func repeat(k string, n int) string { return strings.TrimSpace(strings.Repeat(k+" ", n)) }

// Keys are the remote's buttons. The page sends only a name; the key codes are fixed here.
var Keys = map[string]key{
	"playpause": {"MEDIA_PLAY_PAUSE", true},
	"back30":    {repeat("MEDIA_REWIND", 3), true},
	"fwd30":     {repeat("MEDIA_FAST_FORWARD", 3), true},
	"back300":   {repeat("MEDIA_REWIND", 30), true},
	"fwd300":    {repeat("MEDIA_FAST_FORWARD", 30), true},
	"voldown":   {"VOLUME_DOWN", false},
	"volup":     {"VOLUME_UP", false},
	"mute":      {"VOLUME_MUTE", false},
	"wake":      {"WAKEUP", false},
}

// SetVolume sets the music stream to n (0-100) in one call, with the TV's own volume bar shown
// (--show). Not a media key: it does not wait for VLC.
func (t *TV) SetVolume(ctx context.Context, n int) error {
	n = max(0, min(100, n))
	defer t.forget() // Now playing shows the new value at its next read
	return t.shell(ctx, "volume", "cmd media_session volume --stream 3 --set "+strconv.Itoa(n)+" --show")
}

// Key sends one of Keys. A media key is sent only while VLC plays or is paused (read fresh, not
// from the cache); otherwise ErrNothingPlaying and nothing reaches the TV.
func (t *TV) Key(ctx context.Context, name string) error {
	k, ok := Keys[name]
	if !ok {
		return errors.New("no such button: " + name)
	}
	if k.media && !t.conf().DryRun {
		st, err := t.read(ctx)
		if err != nil {
			return err
		}
		if !st.Active() {
			t.Log.Info("tv: key refused, nothing playing", "key", name)
			return ErrNothingPlaying
		}
	}
	err := t.shell(ctx, "key "+name, "input keyevent "+k.events)
	t.forget()
	return err
}

// State is what the TV reports.
type State struct {
	VLC      int    // VLC's PlaybackState: 3 playing, 2 paused, 1 stopped, 0 = no session
	Title    string // VLC's media description (the title tvcast sent)
	Position int64  // ms, live
	Volume   int    // STREAM_MUSIC, 0-100
	Muted    bool
	DryRun   bool // nothing was read: dry run

	// The snapshot behind Position, for the session's end position (EndPosition).
	Snap    int64   // ms, VLC's position at Updated
	Updated int64   // ms of the TV's elapsed realtime when VLC last changed its state
	Speed   float64 // 1 while playing, 0 paused
	Uptime  int64   // ms of the TV's elapsed realtime at this reading
}

// At is where the playback in last stood at the TV's time t (ms of elapsed realtime): its
// snapshot carried forward while it played. A paused or stopped state stays at its snapshot.
func (s State) At(t int64) int64 {
	if !s.Playing() || s.Updated <= 0 || t <= s.Updated || s.Speed <= 0 {
		return s.Snap
	}
	return s.Snap + int64(float64(t-s.Updated)*s.Speed)
}

// EndPosition is where a playback seen as last ended, read from end, the first state after it:
// a natural end, MEDIA_STOP and BACK all leave
// "state=1, position=0", but that state's updated stamp is the moment it stopped. Without such a
// stamp (VLC gone) the reading's own time is used.
func EndPosition(last, end State) int64 {
	t := end.Uptime
	if end.VLC != 0 && end.Updated > last.Updated {
		t = end.Updated
	}
	if t <= 0 {
		return last.Position
	}
	return last.At(t)
}

func (s State) Playing() bool { return s.VLC == 3 }
func (s State) Paused() bool  { return s.VLC == 2 }
func (s State) Active() bool  { return s.Playing() || s.Paused() }

// StateLine is the one shell line State runs: three parts, split by @@ lines.
const StateLine = `dumpsys media_session; echo @@; cat /proc/uptime; echo @@; dumpsys audio | grep -A6 '^- STREAM_MUSIC:'`

// stateTTL: several pages polling share one read.
const stateTTL = 2 * time.Second

type stateCache struct {
	mu   sync.Mutex
	at   time.Time
	st   State
	err  error
	last string // the last read error logged, so a sleeping TV is not logged every 5 s
}

// State reads VLC's state and the volume. It is not an action on the TV (dumpsys only), so it is
// not logged, except when reading starts or stops failing. Answers are kept for stateTTL.
func (t *TV) State(ctx context.Context) (State, error) {
	if t.conf().DryRun {
		return State{DryRun: true}, nil
	}
	c := &t.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < stateTTL {
		return c.st, c.err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.st, c.err = t.read(ctx)
	c.at = time.Now()
	msg := ""
	if c.err != nil {
		msg = c.err.Error()
	}
	if msg != c.last {
		if msg != "" {
			t.Log.Warn("tv: reading the state failed", "tv", t.conf().Addr, "err", msg)
		} else {
			t.Log.Info("tv: reading the state works again", "tv", t.conf().Addr)
		}
		c.last = msg
	}
	return c.st, c.err
}

// Live is State read fresh, not from the cache: the position a subtitle switch starts from.
func (t *TV) Live(ctx context.Context) (State, error) {
	t.forget()
	return t.State(ctx)
}

// forget drops the cached state, so the next read shows what a key did.
func (t *TV) forget() {
	t.cache.mu.Lock()
	t.cache.at = time.Time{}
	t.cache.mu.Unlock()
}

func (t *TV) read(ctx context.Context) (State, error) {
	out, err := t.run(ctx, StateLine)
	if err != nil {
		return State{}, err
	}
	return ParseState(out), nil
}

var (
	reVLCState = regexp.MustCompile(`state=PlaybackState \{state=(\d+), position=(-?\d+), buffered position=-?\d+, speed=(-?[\d.]+), updated=(\d+)`)
	reUptime   = regexp.MustCompile(`(?m)^\s*([\d.]+)\s+[\d.]+\s*$`)
	reVolume   = regexp.MustCompile(`streamVolume:(\d+)`)
)

// ParseState reads StateLine's output.
func ParseState(out string) State {
	parts := strings.SplitN(out, "\n@@\n", 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	var st State

	// VLC's session: from its package= line to the next session's header.
	lines := strings.Split(parts[0], "\n")
	in := false
	var pos, updated int64
	var speed float64
	for _, l := range lines {
		tl := strings.TrimSpace(l)
		switch {
		case tl == "package=org.videolan.vlc":
			in = true
		case !in:
		case strings.HasPrefix(tl, "package="), strings.HasPrefix(tl, "Audio playback"):
			in = false
		case strings.HasPrefix(tl, "state=PlaybackState"):
			if m := reVLCState.FindStringSubmatch(tl); m != nil {
				st.VLC, _ = strconv.Atoi(m[1])
				pos, _ = strconv.ParseInt(m[2], 10, 64)
				speed, _ = strconv.ParseFloat(m[3], 64)
				updated, _ = strconv.ParseInt(m[4], 10, 64)
			}
		case strings.HasPrefix(tl, "metadata:"):
			if _, d, ok := strings.Cut(tl, "description="); ok {
				// MediaDescription prints "title, subtitle, description"; the title may hold commas.
				if f := strings.Split(d, ", "); len(f) >= 3 {
					d = strings.Join(f[:len(f)-2], ", ")
				}
				if d != "null" {
					st.Title = d
				}
			}
		}
	}

	st.Position, st.Snap, st.Updated, st.Speed = pos, pos, updated, speed
	if m := reUptime.FindStringSubmatch(parts[1]); m != nil {
		if up, err := strconv.ParseFloat(m[1], 64); err == nil {
			st.Uptime = int64(up * 1000)
		}
	}
	if st.Uptime > 0 && updated > 0 && speed > 0 {
		if d := st.Uptime - updated; d > 0 {
			st.Position = pos + int64(float64(d)*speed)
		}
	}

	if m := reVolume.FindStringSubmatch(parts[2]); m != nil {
		st.Volume, _ = strconv.Atoi(m[1])
	}
	st.Muted = strings.Contains(parts[2], "Muted: true")
	return st
}
