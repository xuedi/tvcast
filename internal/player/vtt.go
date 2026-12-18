package player

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// TranscodeStart is where FileFin's transcoded HLS puts media time 0: ffmpeg's MPEG-TS muxer
// starts every stream 1.4 s in, and FileFin's relaunches after a seek (-copyts) keep that.
// FileFin's own player counts time from the playlist, so its cues line up; VLC lays a sidecar's
// cues on the stream's timestamps, which showed every cue 1.4 s early and cut them short.
const TranscodeStart = 1400 * time.Millisecond

// vttTiming is a cue's timing line: start, end, then any cue settings.
var vttTiming = regexp.MustCompile(`^(\s*)((?:\d+:)?\d{1,2}:\d{1,2}[.,]\d{1,3})(\s+-->\s+)((?:\d+:)?\d{1,2}:\d{1,2}[.,]\d{1,3})(.*)$`)

// ShiftVTT moves every cue of a WebVTT file by d; nothing else in it changes.
func ShiftVTT(data []byte, d time.Duration) []byte {
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		m := vttTiming.FindStringSubmatch(strings.TrimSuffix(l, "\r"))
		if m == nil {
			continue
		}
		start, ok1 := vttTime(m[2])
		end, ok2 := vttTime(m[4])
		if !ok1 || !ok2 {
			continue
		}
		cr := ""
		if strings.HasSuffix(l, "\r") {
			cr = "\r"
		}
		lines[i] = m[1] + vttStamp(start+d) + m[3] + vttStamp(end+d) + m[5] + cr
	}
	return []byte(strings.Join(lines, "\n"))
}

// vttTime reads [H:]MM:SS.fff (a comma taken too, as SRT writes it).
func vttTime(s string) (time.Duration, bool) {
	s = strings.Replace(s, ",", ".", 1)
	clock, frac, _ := strings.Cut(s, ".")
	parts := strings.Split(clock, ":")
	var t time.Duration
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0, false
		}
		t = t*60 + time.Duration(n)
	}
	t *= time.Second
	ms, err := strconv.Atoi((frac + "00")[:3]) // ".5" is half a second
	if err != nil {
		return 0, false
	}
	return t + time.Duration(ms)*time.Millisecond, true
}

// vttStamp writes t as HH:MM:SS.mmm; a time before 0 is 0.
func vttStamp(t time.Duration) string {
	if t < 0 {
		t = 0
	}
	ms := t.Milliseconds()
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// Reading is how long a cue stays up so it can be read, by the rules subtitle style guides and
// editors use: a little longer than the speech (LeadOut), enough time for its characters (CPS),
// never less than Min, never more than Max, and ending Gap before the next cue starts. A cue only
// ever gets longer, and its start stays.
type Reading struct {
	LeadOut, Min, Max, Gap time.Duration
	CPS                    float64
}

// DefaultReading: half a second after the speech, 15 characters a second, 1.2 to 7 seconds, and
// 0.12 s (3 frames) before the next cue.
var DefaultReading = Reading{LeadOut: 500 * time.Millisecond, CPS: 15,
	Min: 1200 * time.Millisecond, Max: 7 * time.Second, Gap: 120 * time.Millisecond}

// vttMarkup is what a cue's text carries besides its words: tags, and ASS override blocks
// such as {\an8} that converted subtitles keep.
var vttMarkup = regexp.MustCompile(`<[^>]*>|\{[^}]*\}`)

// LengthenVTT gives every cue of a WebVTT file the reading time r asks for, as far as the next
// cue to start allows; nothing else in it changes. A cue that two speakers share is one cue; a
// cue overlapping the next one on purpose (a sign while someone speaks) is left as it is.
func LengthenVTT(data []byte, r Reading) []byte {
	type cue struct {
		line       int
		start, end time.Duration
		m          []string
		cr         string
		chars      int
	}
	lines := strings.Split(string(data), "\n")
	var cues []cue
	for i, l := range lines {
		m := vttTiming.FindStringSubmatch(strings.TrimSuffix(l, "\r"))
		if m == nil {
			continue
		}
		start, ok1 := vttTime(m[2])
		end, ok2 := vttTime(m[4])
		if !ok1 || !ok2 {
			continue
		}
		var text []string
		for _, t := range lines[i+1:] {
			if t = strings.TrimSpace(t); t == "" {
				break
			}
			text = append(text, t)
		}
		words := strings.Fields(vttMarkup.ReplaceAllString(strings.Join(text, " "), ""))
		c := cue{line: i, start: start, end: end, m: m, chars: utf8.RuneCountInString(strings.Join(words, " "))}
		if strings.HasSuffix(l, "\r") {
			c.cr = "\r"
		}
		cues = append(cues, c)
	}
	starts := make([]time.Duration, len(cues))
	for i, c := range cues {
		starts[i] = c.start
	}
	slices.Sort(starts)
	for _, c := range cues {
		want := max(c.end-c.start+r.LeadOut, r.Min)
		if r.CPS > 0 {
			want = max(want, time.Duration(float64(c.chars)/r.CPS*float64(time.Second)))
		}
		end := c.start + min(want, r.Max)
		if k, _ := slices.BinarySearch(starts, c.start+1); k < len(starts) {
			end = min(end, starts[k]-r.Gap)
		}
		if end > c.end {
			lines[c.line] = c.m[1] + c.m[2] + c.m[3] + vttStamp(end) + c.m[5] + c.cr
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
