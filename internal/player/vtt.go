package player

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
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
