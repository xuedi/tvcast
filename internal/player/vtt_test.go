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

func TestLengthenVTT(t *testing.T) {
	in := "WEBVTT\n\n" +
		"00:00:10.000 --> 00:00:11.000\nShort.\n\n" + // 1 s: the lead-out makes 1.5 s
		"00:00:12.000 --> 00:00:12.500\n<i>This line holds forty-five characters to read</i>\n\n" + // 45 at 15/s: 3 s
		"00:00:20.000 --> 00:00:21.000\n{\\an8}Sign\n\n" + // the next starts at 20.5: kept
		"00:00:20.500 --> 00:00:22.000 align:start\nunder the sign\r\n\n" + // settings and CRLF kept
		"00:00:30.000 --> 00:00:40.000\nlonger than Max: kept\n\n" +
		"00:00:50.000 --> 00:00:51.000\nthe last one\n"
	want := "WEBVTT\n\n" +
		"00:00:10.000 --> 00:00:11.500\nShort.\n\n" +
		"00:00:12.000 --> 00:00:15.000\n<i>This line holds forty-five characters to read</i>\n\n" +
		"00:00:20.000 --> 00:00:21.000\n{\\an8}Sign\n\n" +
		"00:00:20.500 --> 00:00:22.500 align:start\nunder the sign\r\n\n" +
		"00:00:30.000 --> 00:00:40.000\nlonger than Max: kept\n\n" +
		"00:00:50.000 --> 00:00:51.500\nthe last one\n"
	if got := string(LengthenVTT([]byte(in), DefaultReading)); got != want {
		t.Errorf("LengthenVTT:\n%s\nwant:\n%s", got, want)
	}
}

func TestLengthenVTTStopsBeforeTheNext(t *testing.T) {
	in := "00:00:01.000 --> 00:00:01.400\nOne.\n\n" + // the next at 1.5 allows 1.38: kept
		"00:00:01.500 --> 00:00:02.000\nTwo, right after.\n\n" + // 0.5 s, then a gap to 2.6: 2.48
		"00:00:02.600 --> 00:00:03.100\nSame start\n\n" +
		"00:00:02.600 --> 00:00:03.100\nas this one\n\n" + // both may last up to 3.88
		"00:00:04.000 --> 00:00:04.500\nnext\n"
	want := "00:00:01.000 --> 00:00:01.400\nOne.\n\n" +
		"00:00:01.500 --> 00:00:02.480\nTwo, right after.\n\n" +
		"00:00:02.600 --> 00:00:03.800\nSame start\n\n" +
		"00:00:02.600 --> 00:00:03.800\nas this one\n\n" +
		"00:00:04.000 --> 00:00:05.200\nnext\n"
	if got := string(LengthenVTT([]byte(in), DefaultReading)); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
