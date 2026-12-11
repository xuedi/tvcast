package youtube

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

const master = "https://manifest.googlevideo.com/api/manifest/hls_variant/expire/1/id/abc/file/index.m3u8"

// answer is a trimmed yt-dlp -J answer: split DASH streams, HLS formats with the master, and the
// one plain stream with both.
const answer = `{"id": "aqz-KE-bpKQ", "title": "A Test\nFilm \u0007 (4K)", "duration": 634.5, "is_live": false, "live_status": "not_live",
 "formats": [
  {"format_id": "140", "protocol": "https", "vcodec": "none", "acodec": "mp4a.40.2", "url": "https://rr1---sn-x.googlevideo.com/videoplayback?itag=140"},
  {"format_id": "18", "protocol": "https", "vcodec": "avc1.42001E", "acodec": "mp4a.40.2", "width": 640, "height": 360, "url": "https://rr1---sn-x.googlevideo.com/videoplayback?itag=18"},
  {"format_id": "299", "protocol": "https", "vcodec": "avc1.64002A", "acodec": "none", "width": 1920, "height": 1080, "url": "https://rr1---sn-x.googlevideo.com/videoplayback?itag=299"},
  {"format_id": "312", "protocol": "m3u8_native", "vcodec": "avc1.64002A", "acodec": "none", "width": 1920, "height": 1080,
   "url": "https://manifest.googlevideo.com/api/manifest/hls_playlist/itag/312/index.m3u8", "manifest_url": "` + master + `"}
 ]}`

func fake(out, stderr string, err error) (Runner, *[]string) {
	var calls []string
	return func(_ context.Context, bin string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, bin+" "+strings.Join(args, " "))
		if len(args) == 1 && args[0] == "--version" {
			return []byte("2026.12.06\n"), nil, nil
		}
		return []byte(out), []byte(stderr), err
	}, &calls
}

func TestResolveTakesTheMaster(t *testing.T) {
	run, calls := fake(answer, "", nil)
	r := &Resolver{Run: run}
	r.Set("yt-dlp", 0)
	v, err := r.Resolve(context.Background(), "aqz-KE-bpKQ")
	if err != nil {
		t.Fatal(err)
	}
	if v.Master != master || v.Stream() != master || v.Direct != "" || v.Live || v.Length != 634500 {
		t.Errorf("%+v", v)
	}
	if v.Title != "A Test Film (4K)" {
		t.Errorf("title %q", v.Title)
	}
	if want := "yt-dlp -J --no-playlist --no-warnings -- https://www.youtube.com/watch?v=aqz-KE-bpKQ"; (*calls)[0] != want {
		t.Errorf("ran %q", (*calls)[0])
	}
	if r.Max() != DefaultMax {
		t.Errorf("max %d", r.Max())
	}
}

func TestResolveWithoutAMasterTakesTheBestPlainStream(t *testing.T) {
	noHLS := strings.Replace(answer, `"manifest_url": "`+master+`"`, `"manifest_url": ""`, 1)
	run, _ := fake(noHLS, "", nil)
	r := &Resolver{Run: run}
	r.Set("yt-dlp", 720)
	v, err := r.Resolve(context.Background(), "aqz-KE-bpKQ")
	if err != nil {
		t.Fatal(err)
	}
	if v.Master != "" || !strings.HasSuffix(v.Direct, "itag=18") || v.Height != 360 {
		t.Errorf("%+v", v)
	}
}

func TestResolveRefuses(t *testing.T) {
	r := &Resolver{}
	if _, err := r.Resolve(context.Background(), "aqz-KE-bpKQ"); !errors.Is(err, ErrOff) {
		t.Errorf("off: %v", err)
	}
	run, calls := fake(answer, "", nil)
	r = &Resolver{Run: run}
	r.Set("yt-dlp", 0)
	for _, id := range []string{"", "short", "aqz-KE-bpKQ; rm", "--exec=x12"} {
		if _, err := r.Resolve(context.Background(), id); err == nil {
			t.Errorf("%q resolved", id)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("yt-dlp ran for a bad id: %v", *calls)
	}
	// a stream on another host is not taken
	elsewhere := strings.ReplaceAll(answer, "googlevideo.com", "example.org")
	run, _ = fake(elsewhere, "", nil)
	r.Run = run
	if _, err := r.Resolve(context.Background(), "aqz-KE-bpKQ"); err == nil || !strings.Contains(err.Error(), "no stream") {
		t.Errorf("foreign hosts: %v", err)
	}
	run, _ = fake(`{"id": "x", "live_status": "is_upcoming", "formats": []}`, "", nil)
	r.Run = run
	if _, err := r.Resolve(context.Background(), "aqz-KE-bpKQ"); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Errorf("upcoming: %v", err)
	}
}

func TestErrorsInPlainWords(t *testing.T) {
	for stderr, want := range map[string]string{
		"WARNING: x\nERROR: [youtube] aqz-KE-bpKQ: Sign in to confirm your age. This video may be inappropriate": "age-restricted",
		"ERROR: [youtube] aqz-KE-bpKQ: Sign in to confirm you’re not a bot":                                      "not a bot",
		"ERROR: [youtube] aqz-KE-bpKQ: Private video. Sign in if you've been granted access":                     "private",
		"ERROR: [youtube] aqz-KE-bpKQ: Video unavailable. This video has been removed":                           "YouTube says: Video unavailable",
		"ERROR: something new": "yt-dlp: something new (an update",
		"":                     "yt-dlp failed",
	} {
		run, _ := fake("", stderr, errors.New("exit status 1"))
		r := &Resolver{Run: run}
		r.Set("yt-dlp", 0)
		if _, err := r.Resolve(context.Background(), "aqz-KE-bpKQ"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", stderr, err, want)
		}
	}
	run, _ := fake("", "", &exec.Error{Name: "yt-dlp", Err: exec.ErrNotFound})
	r := &Resolver{Run: run}
	r.Set("/opt/yt-dlp", 0)
	if _, err := r.Resolve(context.Background(), "aqz-KE-bpKQ"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("missing: %v", err)
	}
}

func TestCheck(t *testing.T) {
	run, _ := fake(answer, "", nil)
	ver, v, err := Check(context.Background(), run, "yt-dlp", "aqz-KE-bpKQ", 1080)
	if err != nil || ver != "2026.12.06" || v.Master != master {
		t.Errorf("%q %+v %v", ver, v, err)
	}
}

func TestParseLink(t *testing.T) {
	for in, want := range map[string]Link{
		"https://www.youtube.com/watch?v=aqz-KE-bpKQ":                  {ID: "aqz-KE-bpKQ"},
		"https://www.youtube.com/watch?v=aqz-KE-bpKQ&t=90s":            {ID: "aqz-KE-bpKQ", Start: 90000},
		"https://www.youtube.com/watch?v=aqz-KE-bpKQ&list=PL1&index=3": {ID: "aqz-KE-bpKQ"},
		"youtube.com/watch?v=aqz-KE-bpKQ&t=1h2m3s":                     {ID: "aqz-KE-bpKQ", Start: 3723000},
		"https://youtu.be/aqz-KE-bpKQ?t=75":                            {ID: "aqz-KE-bpKQ", Start: 75000},
		"https://m.youtube.com/watch?v=aqz-KE-bpKQ":                    {ID: "aqz-KE-bpKQ"},
		"https://music.youtube.com/watch?v=aqz-KE-bpKQ":                {ID: "aqz-KE-bpKQ"},
		"https://www.youtube.com/shorts/ljj8nhLYt6A":                   {ID: "ljj8nhLYt6A"},
		"https://www.youtube.com/live/aqz-KE-bpKQ?si=x":                {ID: "aqz-KE-bpKQ"},
		"https://www.youtube-nocookie.com/embed/aqz-KE-bpKQ?start=30":  {ID: "aqz-KE-bpKQ", Start: 30000},
		"  aqz-KE-bpKQ ": {ID: "aqz-KE-bpKQ"},
	} {
		got, ok := ParseLink(in)
		if !ok || got != want {
			t.Errorf("%q: %+v %v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "hello", "https://vimeo.com/123456789", "https://www.youtube.com/watch?v=short",
		"https://www.youtube.com/channel/UCabcdefghij", "https://evil.example/watch?v=aqz-KE-bpKQ",
		"https://youtube.com.evil.example/watch?v=aqz-KE-bpKQ", "ftp://youtube.com/watch?v=aqz-KE-bpKQ"} {
		if got, ok := ParseLink(in); ok {
			t.Errorf("%q read as %+v", in, got)
		}
	}
}

func TestAllowedAndCleanTitle(t *testing.T) {
	for u, want := range map[string]bool{
		"https://rr3---sn-a.googlevideo.com/videoplayback": true,
		"https://manifest.googlevideo.com/api/manifest":    true,
		"http://manifest.googlevideo.com/api/manifest":     false,
		"https://googlevideo.com.evil.example/x":           false,
		"https://evilgooglevideo.com/x":                    false,
	} {
		if Allowed(u) != want {
			t.Errorf("%s: %v", u, !want)
		}
	}
	if got := CleanTitle(strings.Repeat("ab ", 100)); len([]rune(got)) != 120 || !strings.HasSuffix(got, "…") {
		t.Errorf("long title %q", got)
	}
	if CleanTitle(" \n ") != "YouTube" {
		t.Error("an empty title")
	}
}

func TestEnvPutsTheProgramsFolderFirst(t *testing.T) {
	env := []string{"HOME=/home/u", "PATH=/usr/bin"}
	if got := Env(env, "yt-dlp"); strings.Join(got, " ") != "HOME=/home/u PATH=/usr/bin" {
		t.Errorf("from PATH: %v", got)
	}
	if got := Env(env, "/home/u/.local/bin/yt-dlp"); strings.Join(got, " ") != "HOME=/home/u PATH=/home/u/.local/bin:/usr/bin" {
		t.Errorf("a path: %v", got)
	}
	if got := Env([]string{"HOME=/h"}, "/opt/y/yt-dlp"); strings.Join(got, " ") != "HOME=/h PATH=/opt/y" {
		t.Errorf("no PATH: %v", got)
	}
}
