package player

// Subtitles: FileFin's sidecars, put on the TV as a file (VLC 3.7 takes a subtitle only as a
// path on the device, not as a URL), picked by the language FileFin remembers per item.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
)

// PickSubtitle is FileFin's player's rule: the first sidecar of f in lang that is not forced,
// else the first forced one; a sidecar without a language counts as "und". false when lang is ""
// (off) or f has none in it.
func PickSubtitle(f filefin.File, lang string) (filefin.Subtitle, bool) {
	if lang == "" {
		return filefin.Subtitle{}, false
	}
	var forced *filefin.Subtitle
	for i, s := range f.Subtitles {
		if s.Language() != lang {
			continue
		}
		if !s.Forced() {
			return s, true
		}
		if forced == nil {
			forced = &f.Subtitles[i]
		}
	}
	if forced != nil {
		return *forced, true
	}
	return filefin.Subtitle{}, false
}

// LangName is how the page names a language: FileFin's label ("English"), else the tag.
func LangName(m *filefin.Media, lang string) string {
	if lang == "und" {
		return "Unknown language"
	}
	for _, f := range m.Files {
		for _, s := range f.Subtitles {
			if s.Language() == lang && s.Label != "" {
				return s.Label
			}
		}
	}
	return strings.ToUpper(lang)
}

// subtitleFor puts the sidecar of f in lang on the TV for the play on ticket, and returns its
// path there; "" plays without one. Without a language, or with no sidecar in it, the folder on
// the TV is emptied. A failure is a note for the page, never an error: a film does not wait on a
// subtitle.
func (p *Player) subtitleFor(ctx context.Context, m *filefin.Media, f filefin.File, lang, ticket string) (path, note string) {
	if lang == "" {
		p.clean(ctx)
		return "", ""
	}
	sub, ok := PickSubtitle(f, lang)
	if !ok {
		p.clean(ctx)
		return "", fmt.Sprintf("no %s subtitle for %s", LangName(m, lang), Label(m, f))
	}
	data, err := p.Lib.SubtitleFile(ctx, m.ID, f.Index, sub.Index)
	if err == nil && !p.KeepCueTimes() {
		data = LengthenVTT(data, DefaultReading)
	}
	if err == nil && f.Transcode { // the cues onto the HLS stream's timeline
		data = ShiftVTT(data, TranscodeStart)
	}
	if err == nil {
		path, err = p.TV.Push(ctx, data, ticket+".vtt")
	}
	if err != nil {
		p.Log.Warn("player: subtitle not passed, playing without", "media", m.ID, "file", f.Index, "lang", lang, "err", err)
		if _, ok := tv.Explain(err); !ok { // the TV does not answer: emptying the folder would wait for it again
			p.clean(ctx)
		}
		return "", "without subtitles: " + err.Error()
	}
	p.Log.Info("player: subtitle", "media", m.ID, "file", f.Index, "lang", lang, "sub", sub.Index, "path", path)
	return path, ""
}

// clean empties the subtitle folder on the TV; a failure is only logged (the next push empties it).
func (p *Player) clean(ctx context.Context) {
	if err := p.TV.Clean(ctx); err != nil {
		p.Log.Warn("player: emptying the subtitle folder on the TV failed", "err", err)
	}
}

// StoreLang tells FileFin the language chosen on tvcast's page, when it differs from the one it
// remembers, the write FileFin's own player makes. Not in a dry run; a failure is only logged.
func (p *Player) StoreLang(ctx context.Context, m *filefin.Media, lang string) {
	if lang == m.Subtitle {
		return
	}
	if _, dry := p.Settings(); dry {
		p.Log.Info("player: dry run, subtitle language not stored", "media", m.ID, "lang", lang, "was", m.Subtitle)
		return
	}
	if err := p.Lib.SetSubtitle(ctx, m.ID, lang); err != nil {
		p.Log.Warn("player: storing the subtitle language failed", "media", m.ID, "lang", lang, "err", err)
		return
	}
	p.Log.Info("player: subtitle language stored", "media", m.ID, "lang", lang, "was", m.Subtitle)
}

// Plays: VLC plays (or pauses) the session's file, as tvcast started it. In a dry run the TV is
// not read and the session not followed, so the last play counts as playing, at 0:00, and the
// page can be tried without a TV.
func Plays(st tv.State, ss session.Status) bool {
	if st.DryRun {
		return ss.Running || ss.End == session.NotFollowed
	}
	return ss.Running && st.Active() && st.Title == ss.Sent
}

// SwitchSubtitle switches the subtitle of what plays: the same file again, on a new ticket, at
// the live position, with the subtitle in lang or none.
func (p *Player) SwitchSubtitle(ctx context.Context, lang string) (string, error) {
	p.mu.Lock()
	soon := time.Since(p.changed) < SwitchGap
	p.mu.Unlock()
	if soon {
		return "", ErrTooSoon
	}
	ss, ok := p.Sessions.Status()
	if !ok {
		return "", tv.ErrNothingPlaying
	}
	st, err := p.TV.Live(ctx)
	if err != nil {
		return "", err
	}
	if !Plays(st, ss) {
		return "", tv.ErrNothingPlaying
	}
	m, err := p.Lib.Media(ctx, ss.Media)
	if err != nil {
		return "", err
	}
	f, ok := m.File(ss.File)
	if !ok {
		return "", errors.New("the file is gone from FileFin")
	}
	p.Log.Info("player: subtitle switch asked", "media", m.ID, "file", f.Index, "lang", lang, "was", ss.Lang, "position_ms", st.Position)
	t := p.Tickets.Issue(m.ID, f.Index)
	path, note := p.subtitleFor(ctx, m, f, lang, t)
	stream, mime := p.stream(t, m, f)
	if err := p.TV.Play(ctx, stream, mime, ss.Sent, st.Position, path); err != nil {
		p.Tickets.Keep(ss.Ticket) // VLC still plays the old one
		return "", err
	}
	p.Tickets.Keep(t)
	p.sent()
	if !p.Sessions.Switch(t, lang, LangName(m, lang), path != "") {
		p.Log.Warn("player: the session ended during the switch", "media", m.ID)
	}
	p.StoreLang(ctx, m, lang)
	return note, nil
}
