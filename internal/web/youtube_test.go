package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/tv"
	"github.com/xuedi/tvcast/internal/youtube"
)

const ytMasterURL = "https://manifest.googlevideo.com/api/manifest/hls_variant/expire/1/file/index.m3u8"

const ytAnswer = `{"id": "aqz-KE-bpKQ", "title": "A Test Film", "duration": 634.5, "live_status": "not_live",
 "formats": [{"format_id": "312", "protocol": "m3u8_native", "vcodec": "avc1.64002A", "acodec": "none", "height": 1080,
   "url": "https://manifest.googlevideo.com/api/manifest/hls_playlist/itag/312/index.m3u8", "manifest_url": "` + ytMasterURL + `"}]}`

// ytRig is a set-up tvcast with YouTube on and a fake yt-dlp; ran counts its runs.
func ytRig(t *testing.T) (*settingsRig, *int) {
	t.Helper()
	c := complete()
	c.PublicURL = testPublic
	c.YTDLP = "yt-dlp"
	r := rig(t, c)
	ran := 0
	r.s.Videos = &youtube.Resolver{Run: func(_ context.Context, bin string, args ...string) ([]byte, []byte, error) {
		ran++
		if args[0] == "--version" {
			return []byte("2026.12.06\n"), nil, nil
		}
		if strings.HasSuffix(args[len(args)-1], "v=privatevid1") {
			return nil, []byte("ERROR: [youtube] privatevid1: Private video"), errors.New("exit status 1")
		}
		return []byte(ytAnswer), nil, nil
	}}
	r.s.Videos.Set("yt-dlp", 0)
	return r, &ran
}

func TestYouTubeOffByDefault(t *testing.T) {
	r := rig(t, complete())
	if strings.Contains(get(r.h, "/").Body.String(), `href="youtube"`) {
		t.Error("a YouTube link in the navbar while YouTube is off")
	}
	if body := get(r.h, "/youtube").Body.String(); !strings.Contains(body, "YouTube is off") {
		t.Errorf("page:\n%s", body)
	}
	w := apiPost(r.h, "moz-extension://abc", `{"url": "https://youtu.be/aqz-KE-bpKQ"}`)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "YouTube is off") {
		t.Errorf("api: %d %s", w.Code, w.Body)
	}
	if len(r.tk.videos) != 0 || r.tv.plays != 0 {
		t.Error("played with YouTube off")
	}
	if w := get(r.h, "/api/youtube"); !strings.Contains(w.Body.String(), `"youtube":false`) {
		t.Errorf("GET says on: %s", w.Body)
	}
}

func TestPlayYouTubeFromThePage(t *testing.T) {
	r, _ := ytRig(t)
	if !strings.Contains(get(r.h, "/").Body.String(), `href="youtube"`) {
		t.Error("no YouTube link in the navbar")
	}
	if body := get(r.h, "/youtube").Body.String(); !strings.Contains(body, `name="link"`) {
		t.Fatalf("page:\n%s", body)
	}
	w := post(r.h, "/youtube", url.Values{"link": {"https://www.youtube.com/watch?v=aqz-KE-bpKQ&t=2m"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "youtube?playing=1" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if r.tk.videos[0] != ytMasterURL+" 1080 googlevideo.com,youtube.com" || r.tk.revoked != 1 || r.ss.replaced != 1 {
		t.Errorf("tickets %v revoked %d replaced %d", r.tk.videos, r.tk.revoked, r.ss.replaced)
	}
	want := testPublic + "/s/VIDEO/u/https/manifest.googlevideo.com/api/manifest/hls_variant/expire/1/file/index.m3u8"
	if r.tv.url != want || r.tv.mime != "application/vnd.apple.mpegurl" || r.tv.title != "A Test Film" || r.tv.position != 120000 || r.tv.sub != "" {
		t.Errorf("play %q %q %q %d %q", r.tv.url, r.tv.mime, r.tv.title, r.tv.position, r.tv.sub)
	}
	s := r.ss.starts[0]
	if !s.Web || s.Live || s.Media != "" || s.Sent != "A Test Film" || s.Ticket != "VIDEO" || s.Length != 634500 || s.Next != "" {
		t.Errorf("session %+v", s)
	}
	if body := get(r.h, "/youtube?playing=1").Body.String(); !strings.Contains(body, "Playing A Test Film on the TV.") {
		t.Errorf("notice:\n%s", body)
	}
	// the remote page leads back here; seeking works (it is not live)
	r.tv.state = tv.State{VLC: 3, Title: "A Test Film", Position: 130000}
	if body := get(r.h, "/remote").Body.String(); !strings.Contains(body, `href="youtube">← YouTube`) {
		t.Errorf("remote:\n%s", body)
	}
	if w := post(r.h, "/key", url.Values{"k": {"fwd30"}}); w.Code != http.StatusSeeOther || len(r.tv.keys) != 1 {
		t.Errorf("seek: %d %v", w.Code, r.tv.keys)
	}
}

func TestYouTubePageErrors(t *testing.T) {
	r, ran := ytRig(t)
	for link, want := range map[string]string{
		"https://vimeo.com/123456789":                 "not a link to a YouTube video",
		"https://www.youtube.com/watch?v=privatevid1": "the video is private",
	} {
		w := post(r.h, "/youtube", url.Values{"link": {link}})
		loc, _ := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusSeeOther || !strings.Contains(loc.Query().Get("error"), want) {
			t.Errorf("%s: %d %q", link, w.Code, w.Header().Get("Location"))
		}
	}
	if *ran != 1 || r.tv.plays != 0 {
		t.Errorf("yt-dlp ran %d times, %d plays", *ran, r.tv.plays)
	}
	r.tv.err = errors.New("adb: device offline")
	w := post(r.h, "/youtube", url.Values{"link": {"https://youtu.be/aqz-KE-bpKQ"}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "youtube?") || r.tk.revoked < 2 {
		t.Errorf("TV error: %d %q revoked %d", w.Code, w.Header().Get("Location"), r.tk.revoked)
	}
}

func apiPost(h http.Handler, origin, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/youtube", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestYouTubeAPIFromTheAddOn(t *testing.T) {
	r, _ := ytRig(t)
	// the preflight, as Firefox sends it
	req := httptest.NewRequest(http.MethodOptions, "/api/youtube", nil)
	req.Header.Set("Origin", "moz-extension://0cfffe29-59fa-4540-be91-b13af4f9ff43")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type")
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "moz-extension://0cfffe29-59fa-4540-be91-b13af4f9ff43" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Content-Type") || w.Header().Get("Access-Control-Allow-Methods") != "POST" {
		t.Fatalf("preflight %d %v", w.Code, w.Header())
	}
	w = apiPost(r.h, "moz-extension://0cfffe29-59fa-4540-be91-b13af4f9ff43", `{"url": "https://www.youtube.com/watch?v=aqz-KE-bpKQ&t=10", "t": 95.4}`)
	var a apiAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || !a.OK || a.Title != "A Test Film" ||
		w.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	if r.tv.position != 95400 {
		t.Errorf("start %d: t must win over the link's", r.tv.position)
	}
	// a link that is not YouTube, and bad JSON
	if w := apiPost(r.h, "chrome-extension://abc", `{"url": "https://example.org/watch?v=aqz-KE-bpKQ"}`); w.Code != http.StatusBadRequest {
		t.Errorf("not YouTube: %d %s", w.Code, w.Body)
	}
	if w := apiPost(r.h, "moz-extension://abc", `{"url": `); w.Code != http.StatusBadRequest {
		t.Errorf("bad JSON: %d", w.Code)
	}
	// curl (no Origin) may, as may a form
	req = httptest.NewRequest(http.MethodPost, "/api/youtube", strings.NewReader("url=https%3A%2F%2Fyoutu.be%2Faqz-KE-bpKQ&t=1m"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != 200 || r.tv.position != 60000 {
		t.Errorf("curl: %d %s %d", w.Code, w.Body, r.tv.position)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/youtube", nil)
	req.Header.Set("Origin", "moz-extension://abc")
	w = httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != `{"ok":true,"version":"test","youtube":true}`+"\n" || w.Header().Get("Access-Control-Allow-Origin") != "moz-extension://abc" {
		t.Errorf("GET: %d %s %v", w.Code, w.Body, w.Header())
	}
	req = httptest.NewRequest(http.MethodPut, "/api/youtube", nil)
	w = httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", w.Code)
	}
}

func TestYouTubeAPIRefusesWebPages(t *testing.T) {
	r, ran := ytRig(t)
	for _, origin := range []string{"https://www.youtube.com", "https://evil.example", "null"} {
		w := apiPost(r.h, origin, `{"url": "https://youtu.be/aqz-KE-bpKQ"}`)
		if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: %d %v", origin, w.Code, w.Header())
		}
		req := httptest.NewRequest(http.MethodOptions, "/api/youtube", nil)
		req.Header.Set("Origin", origin)
		ww := httptest.NewRecorder()
		r.h.ServeHTTP(ww, req)
		if ww.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: preflight answered", origin)
		}
	}
	if *ran != 0 || r.tv.plays != 0 {
		t.Errorf("a web page made it play: ran %d, plays %d", *ran, r.tv.plays)
	}
	// the page's own form route stays protected as before
	req := httptest.NewRequest(http.MethodPost, "/youtube", strings.NewReader("link=https%3A%2F%2Fyoutu.be%2Faqz-KE-bpKQ"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || r.tv.plays != 0 {
		t.Errorf("cross-site form: %d", w.Code)
	}
}

func TestYouTubeAPIBeforeSetup(t *testing.T) {
	r := rig(t, nil)
	r.s.Videos = &youtube.Resolver{}
	r.s.Videos.Set("yt-dlp", 0)
	w := apiPost(r.h, "moz-extension://abc", `{"url": "https://youtu.be/aqz-KE-bpKQ"}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not set up") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestYouTubeSettings(t *testing.T) {
	r, ran := ytRig(t)
	body := get(r.h, "/settings").Body.String()
	for _, want := range []string{`id="youtube"`, `name="ytdlp" value="yt-dlp"`, `<option value="1080" selected>1080p</option>`, "yt-dlp 2026.12.06 is there"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	w := post(r.h, "/verify", url.Values{"box": {"youtube"}, "verify": {"youtube"}, "ytdlp": {"/opt/yt-dlp"}, "youtube_max": {"720"}})
	if !strings.Contains(w.Body.String(), "yt-dlp 2026.12.06 finds a test video&#39;s stream (HLS, H.264 up to 720p with sound)") {
		t.Errorf("verify:\n%s", w.Body)
	}
	if *ran < 3 {
		t.Errorf("yt-dlp ran %d times", *ran)
	}
	w = post(r.h, "/settings", url.Values{"box": {"youtube"}, "ytdlp": {"/opt/yt-dlp"}, "youtube_max": {"720"}})
	if w.Code != http.StatusSeeOther || len(r.applied) != 1 || r.applied[0].YTDLP != "/opt/yt-dlp" || r.applied[0].YouTubeMax != 720 {
		t.Fatalf("save %d %v", w.Code, r.applied)
	}
	saved, _, err := config.Load(r.path)
	if err != nil || saved.YTDLP != "/opt/yt-dlp" || saved.YouTubeHeight() != 720 || saved.Source().Token != "ffpat_stored" {
		t.Errorf("saved %+v %v", saved, err)
	}
	if w := post(r.h, "/settings", url.Values{"box": {"youtube"}, "ytdlp": {"yt-dlp"}, "youtube_max": {"2160"}}); w.Code != http.StatusBadRequest {
		t.Errorf("2160 saved: %d", w.Code)
	}
	if w := post(r.h, "/settings", url.Values{"box": {"youtube"}, "ytdlp": {""}, "youtube_max": {"1080"}}); w.Code != http.StatusSeeOther {
		t.Errorf("switching it off: %d", w.Code)
	}
}
