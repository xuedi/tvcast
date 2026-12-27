// Package player plays on the TV: a file of a FileFin item, a live channel or a YouTube video, as a new session
// that ends the last one. It issues the relay ticket VLC plays from, puts the subtitle on the TV
// as a file, starts VLC, and follows the play (internal/session). It also plays the next
// episode, on a press or by itself after a natural end, switches the subtitle of what plays, and
// stops. The page (internal/web) only asks for these.
package player

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
	"github.com/xuedi/tvcast/internal/youtube"
)

// Library is the FileFin the player reads and writes (filefin.Client).
type Library interface {
	Media(ctx context.Context, id string) (*filefin.Media, error)
	SubtitleFile(ctx context.Context, id string, n, k int) ([]byte, error)
	SetSubtitle(ctx context.Context, id, lang string) error
}

// TV is what the player sends to the TV (tv.TV).
type TV interface {
	Play(ctx context.Context, url, mime, title string, position int64, sub string) error
	Push(ctx context.Context, data []byte, name string) (string, error)
	Clean(ctx context.Context) error
	Stop(ctx context.Context) error
	State(ctx context.Context) (tv.State, error)
	Live(ctx context.Context) (tv.State, error)
}

// Tickets are the relay's (relay.Relay).
type Tickets interface {
	Issue(mediaID string, file int) string
	IssueLive(channelURL, audio string) (ticket, path string, err error)
	Audio(ticket string) (tracks []string, playing string)
	IssueVideo(streamURL string, maxHeight int, domains []string) (ticket, path string, err error)
	RevokeAll()
	Keep(ticket string)
}

// Sessions follow the plays (session.Manager).
type Sessions interface {
	Replace(ctx context.Context)
	Start(s session.Session)
	StopAsked()
	Status() (session.Status, bool)
	Switch(ticket, lang, name string, on bool) bool
}

// Player plays on the TV. Set gives it the address the TV reaches tvcast at.
type Player struct {
	Lib      Library
	TV       TV
	Tickets  Tickets
	Sessions Sessions
	Log      *slog.Logger

	mu        sync.Mutex
	publicURL string    // how the TV reaches tvcast, no trailing slash
	dryRun    bool      // store no subtitle language in FileFin
	keepTimes bool      // subtitles keep their cue times, not lengthened for reading
	changed   time.Time // the last play or switch sent to VLC
}

var (
	ErrNoNext  = errors.New("there is no next episode")
	ErrTooSoon = errors.New("the TV is still starting the last change")
	ErrNoTrack = errors.New("the channel has no such audio track")
)

// SwitchGap is the least time between a play or switch and the next switch. A switch sent while
// VLC is still opening the last one restarts the file at 0:00 (VLC 3.7 on Fire OS 8: 4 s after
// failed, 11 s after worked).
var SwitchGap = 10 * time.Second

// AutoplayMax is how many episodes may follow a play by themselves.
const AutoplayMax = session.AutoplayMax

// Set takes the settings the player needs.
func (p *Player) Set(publicURL string, dryRun bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publicURL, p.dryRun = strings.TrimSuffix(publicURL, "/"), dryRun
}

// SetKeepCueTimes: true passes subtitles with the cue times they have; false (the default) gives
// short cues more time to read (LengthenVTT).
func (p *Player) SetKeepCueTimes(keep bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keepTimes = keep
}

// KeepCueTimes is what SetKeepCueTimes gave.
func (p *Player) KeepCueTimes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keepTimes
}

// Settings are the address for the TV and the dry run, as Set gave them.
func (p *Player) Settings() (publicURL string, dryRun bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.publicURL, p.dryRun
}

// sent notes that VLC was just sent a play or a switch.
func (p *Player) sent() {
	p.mu.Lock()
	p.changed = time.Now()
	p.mu.Unlock()
}

// Play plays file f of m on the TV from position (ms) as a new session, ending the last one.
// autoplay is how many episodes may follow by themselves, chain how many already did; lang is the
// subtitle language ("" = off). The note says why a subtitle asked for is not shown.
func (p *Player) Play(ctx context.Context, m *filefin.Media, f filefin.File, position int64, autoplay, chain int, lang string) (string, error) {
	title := m.Title
	if l := Label(m, f); l != "Film" {
		title += " " + l
	}
	p.Sessions.Replace(ctx) // its stop report, at the position VLC is at now
	p.Tickets.RevokeAll()   // the TV plays one thing; the last stream ends here
	t := p.Tickets.Issue(m.ID, f.Index)
	stream, mime := p.stream(t, m, f)
	p.Log.Info("player: play asked", "media", m.ID, "title", title, "file", f.Index, "hls", f.Transcode,
		"position_ms", position, "autoplay", autoplay, "chain", chain, "lang", lang)
	sub, note := p.subtitleFor(ctx, m, f, lang, t)
	if err := p.TV.Play(ctx, stream, mime, title, position, sub); err != nil {
		p.Tickets.RevokeAll()
		return "", err
	}
	p.sent()
	next := ""
	if nf, ok := NextFile(m, f.Index); ok {
		next = Label(m, nf)
	}
	p.Sessions.Start(session.Session{Media: m.ID, Title: m.Title, File: f.Index, Label: Label(m, f), Next: next,
		Sent: title, Ticket: t, Length: m.Length(f.Index), Autoplay: autoplay, Chain: chain,
		Lang: lang, SubName: LangName(m, lang), SubOn: sub != ""})
	return note, nil
}

// stream is the relay URL VLC plays file f of m from on ticket t, and its type.
func (p *Player) stream(t string, m *filefin.Media, f filefin.File) (string, string) {
	pub, _ := p.Settings()
	stream := fmt.Sprintf("%s/s/%s/api/media/%s/file/%d", pub, t, m.ID, f.Index)
	if f.Transcode { // FileFin would 307 there; VLC gets the playlist and its type directly
		return stream + "/hls/index.m3u8", "application/vnd.apple.mpegurl"
	}
	return stream, "video/*"
}

// PlayLive plays ch on the TV as a new session, ending the last one. It reports nothing to
// FileFin and has no next episode. It starts with the channel's normal sound (SwitchAudio).
func (p *Player) PlayLive(ctx context.Context, ch config.Channel) error {
	p.Sessions.Replace(ctx)
	p.Tickets.RevokeAll()
	t, path, err := p.Tickets.IssueLive(ch.URL, "")
	if err != nil {
		return err
	}
	stream, mime := p.liveStream(t, path)
	p.Log.Info("player: live play asked", "channel", ch.Title, "url", ch.URL)
	p.clean(ctx) // a play without a subtitle: the last one's file goes
	if err := p.TV.Play(ctx, stream, mime, ch.Title, 0, ""); err != nil {
		p.Tickets.RevokeAll()
		return err
	}
	p.sent()
	p.Sessions.Start(session.Session{Title: ch.Title, Label: "Live", Sent: ch.Title, Ticket: t, Live: true, Stream: ch.URL})
	return nil
}

// liveStream is the relay URL VLC plays a live ticket's path from, and its type.
func (p *Player) liveStream(t, path string) (string, string) {
	pub, _ := p.Settings()
	stream, mime := pub+"/s/"+t+"/"+path, "video/*"
	if pth, _, _ := strings.Cut(path, "?"); strings.HasSuffix(strings.ToLower(pth), ".m3u8") {
		mime = "application/vnd.apple.mpegurl"
	}
	return stream, mime
}

// AudioTracks are the audio tracks of the live channel ss plays, by the broadcaster's names, and
// the one that plays; none for anything else.
func (p *Player) AudioTracks(ss session.Status) (tracks []string, playing string) {
	if !ss.Running || !ss.Live || ss.Stream == "" {
		return nil, ""
	}
	return p.Tickets.Audio(ss.Ticket)
}

// SwitchAudio switches the live channel that plays to its audio track of that name: the channel
// starts again on a new ticket.
func (p *Player) SwitchAudio(ctx context.Context, track string) error {
	ss, ok := p.Sessions.Status()
	if !ok || !ss.Running {
		return tv.ErrNothingPlaying
	}
	tracks, playing := p.AudioTracks(ss)
	if !slices.Contains(tracks, track) {
		return ErrNoTrack
	}
	if track == playing {
		return nil
	}
	p.mu.Lock()
	soon := time.Since(p.changed) < SwitchGap
	p.mu.Unlock()
	if soon {
		return ErrTooSoon
	}
	st, err := p.TV.State(ctx)
	if err != nil {
		return err
	}
	if !Plays(st, ss) {
		return tv.ErrNothingPlaying
	}
	t, path, err := p.Tickets.IssueLive(ss.Stream, track)
	if err != nil {
		return err
	}
	p.Log.Info("player: audio switch asked", "channel", ss.Sent, "track", track, "was", playing)
	stream, mime := p.liveStream(t, path)
	if err := p.TV.Play(ctx, stream, mime, ss.Sent, 0, ""); err != nil {
		p.Tickets.Keep(ss.Ticket) // VLC still plays the old one
		return err
	}
	p.Tickets.Keep(t)
	p.sent()
	if !p.Sessions.Switch(t, "", "", false) {
		p.Log.Warn("player: the session ended during the switch", "channel", ss.Sent)
	}
	return nil
}

// PlayVideo plays a YouTube video, as yt-dlp found it, on the TV from position (ms) as a new
// session, ending the last one: through the relay, cut to maxHeight, from YouTube's hosts only. It
// reports nothing to FileFin and has no next episode; a live stream starts where it is now.
func (p *Player) PlayVideo(ctx context.Context, v *youtube.Video, maxHeight int, position int64) error {
	if v.Live || position < 0 || (v.Length > 0 && position >= v.Length-5000) {
		position = 0 // a start past the end would show nothing
	}
	p.Sessions.Replace(ctx)
	p.Tickets.RevokeAll()
	t, path, err := p.Tickets.IssueVideo(v.Stream(), maxHeight, youtube.Domains)
	if err != nil {
		return err
	}
	pub, _ := p.Settings()
	stream, mime := pub+"/s/"+t+"/"+path, "video/*"
	if v.Master != "" {
		mime = "application/vnd.apple.mpegurl"
	}
	p.Log.Info("player: youtube play asked", "video", v.ID, "title", v.Title, "hls", v.Master != "", "live", v.Live,
		"position_ms", position, "max", maxHeight)
	p.clean(ctx)
	if err := p.TV.Play(ctx, stream, mime, v.Title, position, ""); err != nil {
		p.Tickets.RevokeAll()
		return err
	}
	p.sent()
	label := "YouTube"
	if v.Live {
		label = "Live"
	}
	p.Sessions.Start(session.Session{Title: v.Title, Label: label, Sent: v.Title, Ticket: t, Length: v.Length, Web: true, Live: v.Live})
	return nil
}

// Stop stops what plays and ends its session and its stream; the subtitle file goes too.
func (p *Player) Stop(ctx context.Context) error {
	p.Sessions.StopAsked()
	err := p.TV.Stop(ctx)
	p.Tickets.RevokeAll()
	if err == nil {
		p.clean(ctx)
	}
	return err
}

// Next plays the episode after the session's (the running one, or the last one that ended), from
// its start. With autoplay on, the row starts over at AutoplayMax.
func (p *Player) Next(ctx context.Context) error {
	st, ok := p.Sessions.Status()
	if !ok || st.Next == "" {
		return ErrNoNext
	}
	m, err := p.Lib.Media(ctx, st.Media)
	if err != nil {
		return err
	}
	nf, ok := NextFile(m, st.File)
	if !ok {
		return ErrNoNext
	}
	autoplay := 0
	if st.Autoplay > 0 || st.Chain > 0 {
		autoplay = AutoplayMax
	}
	p.Log.Info("player: next episode asked", "media", m.ID, "from", st.Label, "next", Label(m, nf), "lang", st.Lang)
	_, err = p.Play(ctx, m, nf, 0, autoplay, 0, st.Lang)
	return err
}

// Autoplay starts the next episode after a natural end of prev (session.Manager.OnEnded), as
// the play that switched it on asked for, unless VLC is already playing something else.
func (p *Player) Autoplay(prev session.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if st, err := p.TV.State(ctx); err != nil || st.Active() {
		p.Log.Info("player: autoplay skipped, the TV plays something or does not answer", "media", prev.Media, "err", err)
		return
	}
	m, err := p.Lib.Media(ctx, prev.Media)
	if err != nil {
		p.Log.Warn("player: autoplay: reading the media failed", "media", prev.Media, "err", err)
		return
	}
	nf, ok := NextFile(m, prev.File)
	if !ok {
		return
	}
	p.Log.Info("player: autoplay", "media", m.ID, "next", Label(m, nf), "count", prev.Chain+1, "of", AutoplayMax)
	if _, err := p.Play(ctx, m, nf, 0, prev.Autoplay-1, prev.Chain+1, prev.Lang); err != nil {
		p.Log.Warn("player: autoplay failed", "media", m.ID, "err", err)
	}
}

// Label names a file on the media page and in VLC: S01E02 for an episode, else its name.
func Label(m *filefin.Media, f filefin.File) string {
	switch {
	case f.Season > 0 || f.Episode > 0:
		return fmt.Sprintf("S%02dE%02d", f.Season, f.Episode)
	case len(m.Files) > 1:
		return f.Name
	}
	return "Film"
}

// NextFile is the file after n in FileFin's episode order (by season, then episode, like its
// player's list); false after the last one.
func NextFile(m *filefin.Media, n int) (filefin.File, bool) {
	files := slices.Clone(m.Files)
	slices.SortStableFunc(files, func(a, b filefin.File) int {
		if a.Season != b.Season {
			return a.Season - b.Season
		}
		return a.Episode - b.Episode
	})
	for i, f := range files {
		if f.Index == n && i+1 < len(files) {
			return files[i+1], true
		}
	}
	return filefin.File{}, false
}
