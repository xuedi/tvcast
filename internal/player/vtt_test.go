package player

import (
	"testing"
	"time"
)

func TestShiftVTT(t *testing.T) {
	in := "WEBVTT\n\n" +
		"00:01:37.670 --> 00:01:38.900\n<font size=\"26\">Hello.</font>\n\n" +
		"59:58.900 --> 01:00:00.000 align:start position:10%\nsettings kept\n\n" +
		"00:00:01,5 --> 00:00:02,25\r\ncomma and short fractions\r\n\n" +
		"a line with --> in it stays\n"
	want := "WEBVTT\n\n" +
		"00:01:39.070 --> 00:01:40.300\n<font size=\"26\">Hello.</font>\n\n" +
		"01:00:00.300 --> 01:00:01.400 align:start position:10%\nsettings kept\n\n" +
		"00:00:02.900 --> 00:00:03.650\r\ncomma and short fractions\r\n\n" +
		"a line with --> in it stays\n"
	if got := string(ShiftVTT([]byte(in), TranscodeStart)); got != want {
		t.Errorf("ShiftVTT:\n%s\nwant:\n%s", got, want)
	}
}

func TestShiftVTTNotBeforeZero(t *testing.T) {
	got := string(ShiftVTT([]byte("00:00:00.500 --> 00:00:02.000\nx\n"), -time.Second))
	if want := "00:00:00.000 --> 00:00:01.000\nx\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
