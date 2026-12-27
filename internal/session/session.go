// Package session follows a play tvcast started until VLC ends it, and tells FileFin how far it
// got, like FileFin's own player: a checkpoint every 30 s of playing, and pause, stop and ended.
//
// The watcher only reads the TV (tv.State, the cached dumpsys read the page uses too), every
// 10 s, every 2 s in the last minute of a file whose length is known. It never sends a key or an
// intent. What it knows about an end, measured with VLC 3.7.1 on Fire OS 8: a natural end, MEDIA_STOP and BACK all leave VLC at "state=1, position=0", but that state's
// updated stamp says when it stopped, so the last snapshot carried forward to it is where it
// stopped (tv.EndPosition). A play VLC never shows ends as NeverStarted, with what the relay saw
// of its stream (Unplayed): nothing fetched, fetched from another address, or fetched and not
// played. A natural end is an end position at the file's length, or, for a
// direct file without a known length, the relay having served it to its last byte.
//
// A subtitle switch (Switch) is not a new session: VLC is sent the same file on a new ticket at
// its live position, and the session goes on with that ticket. For SwitchWait after it, a reading
// that does not show the session playing is taken for the re-buffer, not an end.
//
// Nothing is reported before a session has played 2 minutes: a short look or a mis-tap must not move FileFin's "Continue"), and nothing at all in a dry run.
package session

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xuedi/tvcast/internal/relay"
	"github.com/xuedi/tvcast/internal/tv"
)

// TV is what the watcher reads (tv.TV).
type TV interface {
	State(ctx context.Context) (tv.State, error)
}

// Library takes the reports (filefin.Client).
type Library interface {
	Progress(ctx context.Context, id string, file int, position, duration float64, event string) error
}

// Streams is what the relay saw of a ticket's stream (relay.Relay).
type Streams interface {
	Info(ticket string) (relay.Info, bool)
}

// Session is one play: what tvcast started and how it was asked for.
type Session struct {
	Media  string // FileFin media id
	Title  string // the media's title
	File   int    // the file's index
	Label  string // S01E02 or the file name; "Film" for a single file
	Next   string // the next file's label in episode order; "" = none
	Sent   string // the title sent to VLC, which VLC reports back
	Ticket string // the relay ticket of the stream
	Length int64  // ms, from FileFin; 0 = not known (an HLS file's comes from the relay)

	Lang    string // the subtitle language asked for, FileFin's tag ("en", "und"); "" = off
	SubName string // its name on the page ("English")
	SubOn   bool   // a sidecar in Lang went to VLC with this play

	Live   bool   // a live channel: nothing is reported to FileFin, there is no next episode
	Stream string // a live channel's stream URL, to start it again with another audio track
	Web    bool   // a video from the web (YouTube): seekable, but reported to nobody, no next episode

	Autoplay int // episodes still to start by themselves after this one (0 = off)
	Chain    int // episodes started by themselves so far in this row

	Started time.Time
}

// End is how a session ended.
type End string

const (
	Ended        End = "ended"         // VLC reached the end of the file
	Stopped      End = "stopped"       // Stop, Back, or VLC gone
	Replaced     End = "replaced"      // a new play from tvcast
	Other        End = "other"         // VLC plays something tvcast did not start
	NeverStarted End = "never started" // VLC did not show it within StartWait
	Lost         End = "lost"          // the TV did not answer for LostAfter
	NotFollowed  End = "not followed"  // dry run: the TV is not read
)

const (
	Every       = 10 * time.Second // between reads
	Near        = 2 * time.Second  // between reads in the last minute of a known length
	NearEnd     = time.Minute
	MinPlay     = 2 * time.Minute  // nothing is reported before this much playing
	Checkpoint  = 30 * time.Second // of playing, between checkpoints
	EndMargin   = 10 * time.Second // an end position this close to the length is the end
	StartWait   = time.Minute      // for VLC to show the title
	LostAfter   = 10 * time.Minute // of the TV not answering
	AutoplayMax = 3                // episodes in a row without a press
	SwitchWait  = 15 * time.Second // after a switch, for VLC to show the session again
)

// Status is what the page shows: the session being followed, or the last one.
type Status struct {
	Session
	Length   int64     // ms, the best known; 0 = not known
	Running  bool      // still followed; false = the last one, ended
	End      End       // how it ended, when not running
	Unplayed *Unplayed // why, when it ended as NeverStarted
}

// Unplayed is what the relay saw of a play VLC never showed: the reason it did not start.
type Unplayed struct {
	Fetched     bool   // the TV asked for the stream: VLC got it and did not play it
	RefusedFrom string // the stream was asked for from this address, not the TV's
}

type Manager struct {
	TV      TV
	Lib     Library
	Streams Streams
	Log     *slog.Logger
	DryRun  bool // report nothing: log what would be sent; changed with SetDryRun once in use
	// OnEnded runs after a natural end of a session with Autoplay left, in its own goroutine.
	OnEnded func(Session)

	now   func() time.Time // tests
	first time.Duration    // the first read after a start

	mu   sync.Mutex
	cur  *watch
	last Status

	dryMu sync.RWMutex // guards DryRun against SetDryRun
}

// SetDryRun switches the reports off (true) or on, for the settings page.
func (m *Manager) SetDryRun(on bool) {
	m.dryMu.Lock()
	m.DryRun = on
	m.dryMu.Unlock()
}

func (m *Manager) dry() bool {
	m.dryMu.RLock()
	defer m.dryMu.RUnlock()
	return m.DryRun
}

type watch struct {
	s         Session
	quit      chan struct{} // closed by Replace
	done      chan struct{} // closed when the watcher has finished
	final     tv.State      // Replace's reading, set before quit is closed
	finalErr  error
	stopAsked atomic.Bool // Stop pressed on tvcast's page: never a natural end
	switched  time.Time   // the last switch; with s's Ticket and subtitle, under Manager.mu

	seen     bool     // VLC has shown this session's title playing or paused
	last     tv.State // the last reading of it while it played or was paused
	lastAt   time.Time
	lastOK   time.Time
	played   time.Duration // playing time seen
	reported time.Duration // played at the last report
	reports  int
	length   int64 // ms, the best known
	eof      bool  // the relay served the file to its last byte, at the last look
	fetched  bool  // the TV asked the relay for the stream, at the last look
	refused  string
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// Start follows s; the session before it must have been ended with Replace.
func (m *Manager) Start(s Session) {
	go m.run(m.track(s))
}

// track makes s the session being followed.
func (m *Manager) track(s Session) *watch {
	if s.Started.IsZero() {
		s.Started = m.clock()
	}
	w := &watch{s: s, quit: make(chan struct{}), done: make(chan struct{}), length: s.Length, lastOK: s.Started}
	m.mu.Lock()
	m.cur = w
	m.last = Status{Session: s, Length: s.Length, Running: true}
	m.mu.Unlock()
	m.Log.Info("session: start", "media", s.Media, "title", s.Sent, "file", s.File, "length", clock(s.Length),
		"autoplay", s.Autoplay, "chain", s.Chain, "dry_run", m.dry())
	return w
}

// Replace ends the session being followed, before tvcast starts something new: it reads the TV
// once more, so the stop report has the position VLC is at now.
func (m *Manager) Replace(ctx context.Context) {
	m.mu.Lock()
	w := m.cur
	m.cur = nil
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.final, w.finalErr = m.TV.State(ctx)
	close(w.quit) // the watcher reports the stop in its own time; the new play does not wait
}

// StopAsked notes that Stop was pressed on tvcast's page: the session's end is a stop, whatever
// its position, so it never starts the next episode.
func (m *Manager) StopAsked() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur != nil {
		m.cur.stopAsked.Store(true)
	}
}

// Switch notes a switch of the subtitle, or of a live channel's audio track, in the session being
// followed: VLC plays the same stream on ticket, with the subtitle in lang (on: a sidecar went
// with it). The session goes on; false when there is none (in a dry run, the last one not followed).
func (m *Manager) Switch(ticket, lang, name string, on bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.cur
	if w == nil {
		if m.last.End != NotFollowed {
			return false
		}
		// a dry run: nothing is followed, but the page shows what tvcast would play
		m.last.Ticket, m.last.Lang, m.last.SubName, m.last.SubOn = ticket, lang, name, on
		return true
	}
	if m.last.Ticket == w.s.Ticket {
		m.last.Ticket, m.last.Lang, m.last.SubName, m.last.SubOn = ticket, lang, name, on
	}
	w.s.Ticket, w.s.Lang, w.s.SubName, w.s.SubOn = ticket, lang, name, on
	w.switched = m.clock()
	m.Log.Info("session: switched", "media", w.s.Media, "title", w.s.Sent, "lang", lang, "on", on)
	return true
}

// sess is w's session as it stands (Switch changes its ticket and subtitle).
func (m *Manager) sess(w *watch) (Session, time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return w.s, w.switched
}

// Status is the session being followed, or else the last one; false before any.
func (m *Manager) Status() (Status, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last, m.last.Media != "" || m.last.Live || m.last.Web
}

func (m *Manager) run(w *watch) {
	defer close(w.done)
	wait := m.first
	if wait == 0 {
		wait = 3 * time.Second
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select { // a Replace wins over a reading due at the same time
		case <-w.quit:
			m.replaced(w)
			return
		default:
		}
		select {
		case <-w.quit:
			m.replaced(w)
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		st, err := m.TV.State(ctx)
		cancel()
		if m.observe(w, st, err, m.clock()) {
			return
		}
		t.Reset(w.next(m.clock()))
	}
}

// observe takes one reading; true when the session has ended (and was finished).
func (m *Manager) observe(w *watch, st tv.State, err error, now time.Time) bool {
	switch {
	case err != nil:
		if now.Sub(w.lastOK) > LostAfter {
			m.finish(w, Lost, w.guess(now))
			return true
		}
		return false
	case st.DryRun:
		m.finish(w, NotFollowed, 0)
		return true
	}
	w.lastOK = now
	m.look(w)
	ours := st.Title == w.s.Sent

	if _, sw := m.sess(w); w.seen && !(ours && st.Active()) && now.Sub(sw) < SwitchWait {
		return false // VLC loads the new ticket of a switch
	}

	if !w.seen {
		if ours && st.Active() {
			w.seen, w.last, w.lastAt = true, st, now
			return false
		}
		if now.Sub(w.s.Started) > StartWait {
			m.finish(w, NeverStarted, 0)
			return true
		}
		return false
	}

	if ours && st.Active() {
		if w.last.Playing() {
			w.played += min(now.Sub(w.lastAt), 3*Every) // a gap without readings is not all playing
		}
		switch {
		case st.Paused() && w.last.Playing():
			m.report(w, "pause", st.Position)
		case st.Playing() && w.played-w.reported >= Checkpoint:
			m.report(w, "checkpoint", st.Position)
		}
		w.last, w.lastAt = st, now
		return false
	}

	pos := tv.EndPosition(w.last, st)
	switch {
	case !ours && st.VLC != 0:
		m.finish(w, Other, pos)
	case w.natural(pos):
		m.finish(w, Ended, pos)
	default:
		m.finish(w, Stopped, pos)
	}
	return true
}

// look refreshes what the relay saw: an HLS playlist's length, and whether the file was read to
// its end. Once the ticket is gone (Stop revokes it) the last look stands.
func (m *Manager) look(w *watch) {
	s, _ := m.sess(w)
	if m.Streams == nil || s.Ticket == "" {
		return
	}
	if info, ok := m.Streams.Info(s.Ticket); ok {
		if w.length == 0 && info.Length > 0 {
			w.length = info.Length
			m.mu.Lock()
			if m.cur == w {
				m.last.Length = info.Length
			}
			m.mu.Unlock()
		}
		w.eof, w.fetched, w.refused = info.EOF, info.Fetched, info.RefusedFrom
	}
}

// natural: was an end at pos VLC reaching the end of the file?
func (w *watch) natural(pos int64) bool {
	if w.stopAsked.Load() {
		return false
	}
	if w.length > 0 {
		return pos >= w.length-EndMargin.Milliseconds()
	}
	return w.eof
}

// guess is the position now, from the last reading, when the TV cannot be read.
func (w *watch) guess(now time.Time) int64 {
	if !w.seen {
		return 0
	}
	if w.last.Playing() {
		return w.last.Position + now.Sub(w.lastAt).Milliseconds()
	}
	return w.last.Position
}

// next is the wait until the next reading: shorter in the last minute of a known length, so the
// end position comes from a fresh snapshot.
func (w *watch) next(now time.Time) time.Duration {
	if w.length > 0 && w.last.Playing() && w.length-w.guess(now) < NearEnd.Milliseconds() {
		return Near
	}
	return Every
}

// replaced ends a session for a new play, with Replace's reading.
func (m *Manager) replaced(w *watch) {
	now := m.clock()
	var pos int64
	switch st := w.final; {
	case !w.seen:
	case w.finalErr != nil || st.DryRun:
		pos = w.guess(now)
	case st.Title == w.s.Sent && st.Active():
		pos = st.Position
	default:
		pos = tv.EndPosition(w.last, st)
	}
	m.finish(w, Replaced, pos)
}

// finish reports the end and logs the session's story in one line.
func (m *Manager) finish(w *watch, how End, pos int64) {
	if w.length > 0 && pos > w.length {
		pos = w.length
	}
	switch how {
	case Ended:
		length := w.length
		if length == 0 {
			length = pos // a file without a known length: where it ended is its length
		}
		pos = length
		m.report(w, "ended", pos)
	case Stopped, Replaced, Other, Lost:
		if w.seen {
			m.report(w, "stop", pos)
		}
	}
	short := w.seen && w.played < MinPlay && !w.s.Live && !w.s.Web
	var unplayed *Unplayed
	if how == NeverStarted {
		unplayed = &Unplayed{Fetched: w.fetched, RefusedFrom: w.refused}
		m.Log.Warn("session: VLC did not play it", "title", w.s.Sent, "fetched", w.fetched, "refused_from", w.refused)
	}
	m.Log.Info("session: end", "media", w.s.Media, "title", w.s.Sent, "how", string(how),
		"position", clock(pos), "length", clock(w.length), "played", w.played.Round(time.Second).String(),
		"reports", w.reports, "too_short", short)
	if short {
		m.Log.Info("session: played under 2 minutes, nothing reported", "title", w.s.Sent)
	}

	m.mu.Lock()
	if m.cur == w {
		m.cur = nil
	}
	s := w.s
	if m.last.Ticket == s.Ticket {
		m.last.Running, m.last.End, m.last.Length, m.last.Unplayed = false, how, w.length, unplayed
	}
	m.mu.Unlock()

	if how == Ended && s.Autoplay > 0 && s.Next != "" && m.OnEnded != nil {
		go m.OnEnded(s) // with the subtitle language it has now
	}
}

// report sends one progress report, unless the session is too short, live, from the web, or a
// dry run.
func (m *Manager) report(w *watch, event string, pos int64) {
	if w.played < MinPlay || w.s.Live || w.s.Web {
		return
	}
	w.reported = w.played
	w.reports++
	secs, dur := float64(pos)/1000, float64(w.length)/1000
	if event == "ended" {
		dur = secs
	}
	lvl := slog.LevelInfo
	if event == "checkpoint" {
		lvl = slog.LevelDebug
	}
	if m.dry() {
		m.Log.Info("session: dry run, progress not sent", "media", w.s.Media, "file", w.s.File, "event", event,
			"position", secs, "duration", dur)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Lib.Progress(ctx, w.s.Media, w.s.File, secs, dur, event); err != nil {
		m.Log.Warn("session: progress report failed", "media", w.s.Media, "file", w.s.File, "event", event, "err", err)
		return
	}
	m.Log.Log(ctx, lvl, "session: progress", "media", w.s.Media, "file", w.s.File, "event", event,
		"position", clock(pos), "duration", clock(w.length))
}

// clock is ms as h:mm:ss, "-" for 0 (not known).
func clock(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	s := ms / 1000
	return time.Duration(s * int64(time.Second)).String()
}
