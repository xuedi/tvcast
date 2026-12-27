package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/tv"
)

func withChannels() *config.Config {
	c := complete()
	c.PublicURL = "http://192.168.1.33:8096"
	c.Channels = []config.Channel{
		{Title: "Das Erste", URL: "https://daserste.example/live/de/master.m3u8"},
		{Title: "ZDF", URL: "https://zdf.example/hls/live/de/high/master.m3u8"},
	}
	return c
}

func TestLivePageListsTheChannels(t *testing.T) {
	r := rig(t, withChannels())
	body := get(r.h, "/live").Body.String()
	i, j := strings.Index(body, "▶ Das Erste"), strings.Index(body, "▶ ZDF")
	if i < 0 || j < i || !strings.Contains(body, `name="channel" value="1"`) {
		t.Fatalf("live page:\n%s", body)
	}
	if !strings.Contains(get(r.h, "/").Body.String(), `<a href="live">Live</a>`) {
		t.Error("no Live link in the navbar")
	}
	r2 := rig(t, complete())
	if body := get(r2.h, "/live").Body.String(); !strings.Contains(body, "No channels yet") {
		t.Errorf("empty live page:\n%s", body)
	}
}

func TestPlayAChannel(t *testing.T) {
	r := rig(t, withChannels())
	w := post(r.h, "/play", url.Values{"channel": {"1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "live?playing=1" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if r.tk.live[0] != "https://zdf.example/hls/live/de/high/master.m3u8" || r.ss.replaced != 1 || r.tk.revoked != 1 {
		t.Errorf("live %v replaced %d revoked %d", r.tk.live, r.ss.replaced, r.tk.revoked)
	}
	want := "http://192.168.1.33:8096/s/LIVE/u/https/zdf.example/hls/live/de/high/master.m3u8"
	if r.tv.url != want || r.tv.mime != "application/vnd.apple.mpegurl" || r.tv.title != "ZDF" || r.tv.position != 0 || r.tv.sub != "" {
		t.Errorf("play %q %q %q %d %q", r.tv.url, r.tv.mime, r.tv.title, r.tv.position, r.tv.sub)
	}
	if r.tv.cleaned != 1 {
		t.Errorf("the subtitle folder was not emptied: %d", r.tv.cleaned)
	}
	s := r.ss.starts[0]
	if !s.Live || s.Media != "" || s.Sent != "ZDF" || s.Ticket != "LIVE" || s.Next != "" || s.Autoplay != 0 {
		t.Errorf("session %+v", s)
	}
	// the strip and the remote while it plays: no seeking, back to Live
	if body := get(r.h, "/live?playing=1").Body.String(); strings.Contains(body, `value="back30"`) || !strings.Contains(body, "Playing ZDF on the TV.") {
		t.Errorf("strip while live:\n%s", body)
	}
	r.tv.state = tv.State{VLC: 3, Title: "ZDF", Position: 5000}
	body := get(r.h, "/remote").Body.String()
	for _, not := range []string{`value="back300"`, `value="fwd30"`, `data-ms=`} {
		if strings.Contains(body, not) {
			t.Errorf("remote while live has %q", not)
		}
	}
	if !strings.Contains(body, `href="live">← Live channels`) || !strings.Contains(body, `class="livetag">Live`) {
		t.Errorf("remote while live:\n%s", body)
	}
	// a bad index, and a failing play
	if w := post(r.h, "/play", url.Values{"channel": {"7"}}); w.Code != http.StatusBadRequest {
		t.Errorf("channel 7: %d", w.Code)
	}
	r.tv.err = errors.New("play on the TV: no answer")
	if w := post(r.h, "/play", url.Values{"channel": {"0"}}); !strings.Contains(w.Header().Get("Location"), "live?error=") || r.tk.revoked != 3 {
		t.Errorf("failing play: %q revoked %d", w.Header().Get("Location"), r.tk.revoked)
	}
}

func chForm(rows ...string) url.Values {
	f := url.Values{"box": {"channels"}}
	for i := 0; i+1 < len(rows); i += 2 {
		f.Add("ch_title", rows[i])
		f.Add("ch_url", rows[i+1])
	}
	return f
}

func TestChannelsBox(t *testing.T) {
	r := rig(t, complete())
	body := get(r.h, "/settings").Body.String()
	if !strings.Contains(body, "Live channels") || !strings.Contains(body, "Add a channel") {
		t.Fatalf("no channels box:\n%s", body)
	}
	// add two (the empty row is dropped)
	f := chForm("Das Erste", "https://de.example/m.m3u8", "ZDF", "https://zdf.example/m.m3u8", "", "")
	if w := post(r.h, "/settings", f); w.Code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	c, _, _ := config.Load(r.path)
	if len(c.Channels) != 2 || c.Channels[1].Title != "ZDF" {
		t.Fatalf("saved %+v", c.Channels)
	}
	// move ZDF up, then remove Das Erste (now second)
	f.Set("move", "up:1")
	post(r.h, "/settings", f)
	c, _, _ = config.Load(r.path)
	if c.Channels[0].Title != "ZDF" {
		t.Errorf("after up: %+v", c.Channels)
	}
	f = chForm("ZDF", "https://zdf.example/m.m3u8", "Das Erste", "https://de.example/m.m3u8", "", "")
	f.Set("remove", "1")
	post(r.h, "/settings", f)
	c, _, _ = config.Load(r.path)
	if len(c.Channels) != 1 || c.Channels[0].Title != "ZDF" || c.TV != "10.0.0.3:5555" {
		t.Errorf("after remove: %+v", c)
	}
	// a bad row: nothing saved, the message under it
	w := post(r.h, "/settings", chForm("", "rtsp://x/y", "", ""))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "a title, e.g. Das Erste") || !strings.Contains(w.Body.String(), "want the stream") {
		t.Errorf("bad row: %d\n%s", w.Code, w.Body)
	}
	if c, _, _ = config.Load(r.path); len(c.Channels) != 1 {
		t.Error("a bad row was saved")
	}
}

func TestVerifyAChannel(t *testing.T) {
	r := rig(t, complete())
	var probed []string
	r.s.ProbeLive = func(_ context.Context, u string) (string, error) {
		probed = append(probed, u)
		if strings.Contains(u, "bad") {
			return "", errors.New("it answers 404 Not Found")
		}
		return "HLS, 4 qualities", nil
	}
	f := chForm("ZDF", "https://zdf.example/m.m3u8", "Bad", "https://bad.example/x.m3u8", "", "")
	f.Set("verify", "channel:1")
	w := post(r.h, "/verify", f)
	if w.Code != 200 || len(probed) != 1 || probed[0] != "https://bad.example/x.m3u8" || !strings.Contains(w.Body.String(), "404 Not Found") {
		t.Fatalf("%d %v\n%s", w.Code, probed, w.Body)
	}
	if !strings.Contains(w.Body.String(), `value="https://bad.example/x.m3u8"`) || len(r.applied) != 0 {
		t.Error("the rows were not kept, or something was saved")
	}
}

func TestLiveHasNoPause(t *testing.T) {
	r := rig(t, withChannels())
	post(r.h, "/play", url.Values{"channel": {"0"}})
	r.tv.state = tv.State{VLC: 3, Title: "Das Erste"}
	for _, page := range []string{"/live", "/remote"} {
		if body := get(r.h, page).Body.String(); strings.Contains(body, `value="playpause"`) || !strings.Contains(body, `formaction="stop"`) {
			t.Errorf("%s while live: pause shown or Stop missing", page)
		}
	}
	// a page from before still sends it: refused, nothing reaches the TV
	for _, k := range []string{"playpause", "back30", "fwd300"} {
		req := url.Values{"k": {k}}
		w := post(r.h, "/key", req)
		if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "Live+TV+has+no+pause") {
			t.Errorf("%s: %d %q", k, w.Code, w.Header().Get("Location"))
		}
	}
	if len(r.tv.keys) != 0 {
		t.Errorf("keys sent: %v", r.tv.keys)
	}
	// volume still works
	post(r.h, "/key", url.Values{"k": {"volup"}})
	if len(r.tv.keys) != 1 || r.tv.keys[0] != "volup" {
		t.Errorf("volume: %v", r.tv.keys)
	}
	// once it ends, pause is back
	r.ss.status.Running = false
	if body := get(r.h, "/remote").Body.String(); !strings.Contains(body, `value="playpause"`) {
		t.Error("pause not back after the live play")
	}
}

func TestVolume(t *testing.T) {
	r := rig(t, complete())
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/volume", strings.NewReader("v=23"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Tvcast", "fetch")
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || len(r.tv.keys) != 1 || r.tv.keys[0] != "volume=23" {
		t.Fatalf("%d %v", w.Code, r.tv.keys)
	}
	for _, v := range []string{"-1", "101", "x", ""} {
		if w := post(r.h, "/volume", url.Values{"v": {v}}); w.Code != http.StatusBadRequest {
			t.Errorf("v=%q: %d", v, w.Code)
		}
	}
	// the page knows the TV's volume
	r.tv.state = tv.State{Volume: 20}
	if body := get(r.h, "/remote").Body.String(); !strings.Contains(body, `data-vol="20"`) {
		t.Error("no data-vol on now playing")
	}
	r.tv.state = tv.State{DryRun: true}
	if body := get(r.h, "/remote").Body.String(); strings.Contains(body, `data-vol=`) {
		t.Error("data-vol in a dry run")
	}
}

func TestPresetButton(t *testing.T) {
	c := complete()
	c.Channels = []config.Channel{
		{Title: "Mein ZDF", URL: "https://zdf-hls-15.akamaized.net/hls/live/2016498/de/high/master.m3u8"}, // renamed: counts by URL
		{Title: "Local", URL: "http://192.168.1.5/cam.m3u8"},
	}
	r := rig(t, c)
	body := get(r.h, "/settings").Body.String()
	if !strings.Contains(body, `name="preset" value="de-public"`) || !strings.Contains(body, "13 not added yet") {
		t.Fatalf("no preset button:\n%s", body)
	}
	// pressing it: the box's rows as sent (one edited) plus the 13 missing, in the preset's order
	f := chForm("Mein ZDF", "https://zdf-hls-15.akamaized.net/hls/live/2016498/de/high/master.m3u8", "Local cam", "http://192.168.1.5/cam.m3u8", "", "")
	f.Set("preset", "de-public")
	if w := post(r.h, "/settings", f); w.Code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", w.Code, w.Body)
	}
	saved, _, _ := config.Load(r.path)
	if len(saved.Channels) != 15 || saved.Channels[0].Title != "Mein ZDF" || saved.Channels[1].Title != "Local cam" ||
		saved.Channels[2].Title != "Das Erste" || saved.Channels[14].Title != "WDR" {
		t.Fatalf("saved %d: %+v", len(saved.Channels), saved.Channels)
	}
	// all there: no button
	if body := get(r.h, "/settings").Body.String(); strings.Contains(body, `name="preset"`) {
		t.Error("button still shown with every preset channel added")
	}
	// pressing it again (an old page) adds nothing twice
	post(r.h, "/settings", f)
	if again, _, _ := config.Load(r.path); len(again.Channels) != 15 {
		t.Errorf("added twice: %d", len(again.Channels))
	}
	// a fresh list: the button names no count
	r2 := rig(t, complete())
	if body := get(r2.h, "/settings").Body.String(); !strings.Contains(body, "+ German public TV (ARD, ZDF, arte, regional)</button>") {
		t.Error("fresh list: button text")
	}
}

func TestSwitchAudio(t *testing.T) {
	defer func(g time.Duration) { player.SwitchGap = g }(player.SwitchGap)
	r := rig(t, withChannels())
	to := func(track string) int { return fetchPost(r.h, "/audio", url.Values{"audio": {track}}).Code }
	if c := to("TV Ton"); c != http.StatusConflict {
		t.Errorf("nothing playing: %d", c)
	}
	post(r.h, "/play", url.Values{"channel": {"1"}})
	r.tv.state = tv.State{VLC: 3, Title: "ZDF"}
	if b := get(r.h, "/remote").Body.String(); strings.Contains(b, `name="audio"`) {
		t.Error("a select without tracks")
	}
	r.tk.tracks, r.tk.playing = []string{"TV Ton", "Audio-Deskription"}, "TV Ton"
	b := get(r.h, "/remote").Body.String()
	for _, want := range []string{`<select name="audio" data-send>`, `<option value="TV Ton" selected>`, `<option value="Audio-Deskription">`} {
		if !strings.Contains(b, want) {
			t.Errorf("remote page: no %q in\n%s", want, b)
		}
	}
	if c := to("Audio-Deskription"); c != http.StatusConflict || r.tv.plays != 1 {
		t.Errorf("right after the play: %d, plays %d", c, r.tv.plays)
	}
	player.SwitchGap = 0
	if c := to("TV Ton"); c != http.StatusNoContent || r.tv.plays != 1 {
		t.Errorf("the track that plays: %d, plays %d", c, r.tv.plays)
	}
	if c := to("Klingonisch"); c < 400 || r.tv.plays != 1 {
		t.Errorf("no such track: %d, plays %d", c, r.tv.plays)
	}
	if c := to("Audio-Deskription"); c != http.StatusNoContent {
		t.Fatalf("switch: %d", c)
	}
	if !strings.Contains(r.tv.url, "/s/LIVE2/u/https/zdf.example/") || r.tv.title != "ZDF" || r.tk.playing != "Audio-Deskription" ||
		strings.Join(r.tk.kept, ",") != "LIVE2" || len(r.ss.starts) != 1 || r.ss.status.Ticket != "LIVE2" {
		t.Errorf("tv %+v, tickets %+v, session %+v", r.tv, r.tk, r.ss.status)
	}
	// a switch the TV refuses keeps the old ticket
	r.tv.err = errors.New("no answer")
	if c := to("TV Ton"); c < 400 || r.tk.kept[len(r.tk.kept)-1] != "LIVE2" {
		t.Errorf("failed switch: %d, kept %v", c, r.tk.kept)
	}
}
