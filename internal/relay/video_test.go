package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ytMaster is shaped like YouTube's HLS master: audio renditions, H.264 and VP9 variants from
// 144p to 4K, every URI absolute.
func ytMaster(base string) string {
	return "#EXTM3U\n#EXT-X-INDEPENDENT-SEGMENTS\n" +
		`#EXT-X-MEDIA:URI="` + base + `/a/233.m3u8",TYPE=AUDIO,GROUP-ID="233",NAME="Default",DEFAULT=YES,AUTOSELECT=YES` + "\n" +
		`#EXT-X-MEDIA:URI="` + base + `/a/234.m3u8",TYPE=AUDIO,GROUP-ID="234",NAME="Default",DEFAULT=YES,AUTOSELECT=YES` + "\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=169864,CODECS="avc1.4D400C,mp4a.40.5",RESOLUTION=256x144,FRAME-RATE=30,AUDIO="233"` + "\n" + base + "/v/269.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=3801024,CODECS="avc1.4D4020,mp4a.40.2",RESOLUTION=1280x720,FRAME-RATE=60,AUDIO="234"` + "\n" + base + "/v/311.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=7206106,CODECS="avc1.64002A,mp4a.40.2",RESOLUTION=1920x1080,FRAME-RATE=60,AUDIO="234"` + "\n" + base + "/v/312.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=5511180,CODECS="vp09.00.41.08,mp4a.40.2",RESOLUTION=1920x1080,FRAME-RATE=60,AUDIO="234"` + "\n" + base + "/v/617.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=27993679,CODECS="vp09.00.51.08,mp4a.40.2",RESOLUTION=3840x2160,FRAME-RATE=60,AUDIO="234"` + "\n" + base + "/v/628.m3u8\n"
}

func TestFilterMaster(t *testing.T) {
	in := ytMaster("https://m.example")
	out := FilterMaster(in, 1080)
	for _, gone := range []string{"/v/617.m3u8", "/v/628.m3u8", "vp09"} {
		if strings.Contains(out, gone) {
			t.Errorf("1080: %s kept:\n%s", gone, out)
		}
	}
	for _, kept := range []string{"/v/269.m3u8", "/v/311.m3u8", "/v/312.m3u8", "/a/233.m3u8", "/a/234.m3u8", "#EXT-X-INDEPENDENT-SEGMENTS"} {
		if !strings.Contains(out, kept) {
			t.Errorf("1080: %s dropped:\n%s", kept, out)
		}
	}
	if out := FilterMaster(in, 720); strings.Contains(out, "/v/312.m3u8") || !strings.Contains(out, "/v/311.m3u8") {
		t.Errorf("720:\n%s", out)
	}
	// a portrait short counts by its width
	portrait := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"avc1.64002A,mp4a.40.2\",RESOLUTION=1080x1920\nhttps://m.example/v/s.m3u8\n"
	if FilterMaster(portrait, 1080) != portrait {
		t.Error("a 1080x1920 short was cut at 1080")
	}
	// nothing would be left, or it is not a master: unchanged
	onlyVP9 := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"vp09.00.51.08\",RESOLUTION=3840x2160\nv.m3u8\n"
	media := "#EXTM3U\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:4,\ns1.ts\n#EXT-X-ENDLIST\n"
	if FilterMaster(onlyVP9, 1080) != onlyVP9 || FilterMaster(media, 1080) != media {
		t.Error("changed a playlist it should leave")
	}
}

func TestAttr(t *testing.T) {
	tag := `#EXT-X-STREAM-INF:BANDWIDTH=7206106,CODECS="avc1.64002A,mp4a.40.2",RESOLUTION=1920x1080,AUDIO="234"`
	for name, want := range map[string]string{"BANDWIDTH": "7206106", "CODECS": "avc1.64002A,mp4a.40.2", "RESOLUTION": "1920x1080", "AUDIO": "234"} {
		if v, ok := attr(tag, name); !ok || v != want {
			t.Errorf("%s: %q %v", name, v, ok)
		}
	}
	if _, ok := attr(tag, "FRAME-RATE"); ok {
		t.Error("found an attribute that is not there")
	}
}

func TestIssueVideoOnlyOnItsDomains(t *testing.T) {
	r := newRelay(nil)
	if _, _, err := r.IssueVideo("https://evil.example/x.m3u8", 1080, []string{"googlevideo.com"}); err == nil {
		t.Error("a stream outside the domains got a ticket")
	}
	if _, _, err := r.IssueVideo("https://manifest.googlevideo.com/x.m3u8", 1080, nil); err == nil {
		t.Error("a web video without domains got a ticket")
	}
	_, p, err := r.IssueVideo("https://manifest.googlevideo.com/api/manifest/hls_variant/ip/2001:db8::1/file/index.m3u8", 1080, []string{"googlevideo.com"})
	if err != nil || p != "u/https/manifest.googlevideo.com/api/manifest/hls_variant/ip/2001:db8::1/file/index.m3u8" {
		t.Errorf("%q %v", p, err)
	}
}

// fakeYouTube serves a master, a VOD media playlist with 3 segments of 4 s, a segment, and a
// redirect to a host outside the domains.
func fakeYouTube(t *testing.T) *httptest.Server {
	t.Helper()
	var s *httptest.Server
	s = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, ytMaster(s.URL)+"#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"avc1.4D401E,mp4a.40.2\",RESOLUTION=640x360\nhttps://elsewhere.example/v/x.m3u8\n")
		case "/v/312.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-TARGETDURATION:4\n")
			for range 3 {
				io.WriteString(w, "#EXTINF:4.0,\n"+s.URL+"/seg/1.ts\n")
			}
			io.WriteString(w, "#EXT-X-ENDLIST\n")
		case "/seg/1.ts":
			io.WriteString(w, "TS")
		case "/moved.ts":
			http.Redirect(w, r, "https://elsewhere.example/seg.ts", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestVideoThroughTheRelay(t *testing.T) {
	yt := fakeYouTube(t)
	r := newRelay(nil)
	r.web = yt.Client()
	r.web.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // as the real one
	h := strings.TrimPrefix(yt.URL, "https://")
	id, p, err := r.IssueVideo(yt.URL+"/master.m3u8", 1080, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	pre := "/s/" + id + "/"
	w := liveGet(r, pre+p)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "628.m3u8") || !strings.Contains(body, "\n"+pre+"u/https/"+h+"/v/312.m3u8\n") ||
		!strings.Contains(body, `URI="`+pre+"u/https/"+h+`/a/234.m3u8"`) {
		t.Fatalf("master %d:\n%s", w.Code, body)
	}
	// the media playlist: passed whole (a recording is not trimmed), its length noted
	w = liveGet(r, pre+"u/https/"+h+"/v/312.m3u8")
	if w.Code != 200 || strings.Count(w.Body.String(), "#EXTINF") != 3 {
		t.Fatalf("media %d:\n%s", w.Code, w.Body)
	}
	if info, _ := r.Info(id); info.Length != 12000 || !info.Fetched {
		t.Errorf("info %+v", info)
	}
	if w := liveGet(r, pre+"u/https/"+h+"/seg/1.ts"); w.Code != 200 || w.Body.String() != "TS" {
		t.Errorf("segment %d %q", w.Code, w.Body)
	}
	// the host outside the domains, named by the master or by a redirect, stays shut
	if w := liveGet(r, pre+"u/https/"+h+"/moved.ts"); w.Code != http.StatusFound {
		t.Errorf("redirect %d", w.Code)
	}
	for _, path := range []string{"u/https/elsewhere.example/v/x.m3u8", "u/https/elsewhere.example/seg.ts"} {
		if w := liveGet(r, pre+path); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// YouTube lists auto-dubbed audio next to the original, none of them default: each group keeps
// only the original, marked default.
func TestFilterMasterDubbedAudio(t *testing.T) {
	const dub = `ChQKBWFjb250EgtkdWJiZWQtYXV0bwoNCgRsYW5nEgVlbi1VUw` // acont=dubbed-auto, lang=en-US
	const orig = `ChEKBWFjb250EghvcmlnaW5hbAoNCgRsYW5nEgVkZS1ERQ`    // acont=original, lang=de-DE
	in := "#EXTM3U\n#EXT-X-INDEPENDENT-SEGMENTS\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/233-en.m3u8",TYPE=AUDIO,GROUP-ID="233",LANGUAGE="en-US",NAME="American English - dubbed-auto",YT-EXT-XTAGS="` + dub + `",DEFAULT=NO,AUTOSELECT=YES` + "\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/233-de.m3u8",TYPE=AUDIO,GROUP-ID="233",LANGUAGE="de-DE",NAME="Deutsch (Deutschland) - original",YT-EXT-XTAGS="` + orig + `",DEFAULT=NO,AUTOSELECT=YES` + "\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/234-en.m3u8",TYPE=AUDIO,GROUP-ID="234",LANGUAGE="en-US",NAME="American English - dubbed-auto",YT-EXT-XTAGS="` + dub + `",DEFAULT=NO,AUTOSELECT=YES` + "\r\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/234-de.m3u8",TYPE=AUDIO,GROUP-ID="234",LANGUAGE="de-DE",NAME="Deutsch (Deutschland) - original",DEFAULT=NO,AUTOSELECT=YES` + "\r\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/235-fr.m3u8",TYPE=AUDIO,GROUP-ID="235",NAME="Français",AUTOSELECT=YES` + "\n" +
		`#EXT-X-MEDIA:URI="https://m.example/a/235-it.m3u8",TYPE=AUDIO,GROUP-ID="235",NAME="Italiano",AUTOSELECT=YES` + "\n" +
		`#EXT-X-MEDIA:URI="https://m.example/s/en.m3u8",TYPE=SUBTITLES,GROUP-ID="s",NAME="English"` + "\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=169864,CODECS="avc1.4D400C,mp4a.40.5",RESOLUTION=256x144,AUDIO="233"` + "\nhttps://m.example/v/269.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=3801024,CODECS="avc1.4D4020,mp4a.40.2",RESOLUTION=1280x720,AUDIO="234"` + "\nhttps://m.example/v/311.m3u8\n" +
		`#EXT-X-STREAM-INF:BANDWIDTH=3801025,CODECS="avc1.4D4020,mp4a.40.2",RESOLUTION=1280x720,AUDIO="235"` + "\nhttps://m.example/v/312.m3u8\n"
	out := FilterMaster(in, 1080)
	for _, gone := range []string{"233-en", "234-en", "235-it"} {
		if strings.Contains(out, gone) {
			t.Errorf("%s kept:\n%s", gone, out)
		}
	}
	for _, kept := range []string{
		`233-de.m3u8",TYPE=AUDIO,GROUP-ID="233",LANGUAGE="de-DE",NAME="Deutsch (Deutschland) - original",YT-EXT-XTAGS="` + orig + `",DEFAULT=YES,AUTOSELECT=YES` + "\n",
		`NAME="Deutsch (Deutschland) - original",DEFAULT=YES,AUTOSELECT=YES` + "\r\n", // by its name
		`235-fr.m3u8",TYPE=AUDIO,GROUP-ID="235",NAME="Français",AUTOSELECT=YES,DEFAULT=YES` + "\n",
		"/s/en.m3u8", "/v/269.m3u8", "/v/311.m3u8", "/v/312.m3u8",
	} {
		if !strings.Contains(out, kept) {
			t.Errorf("missing %q:\n%s", kept, out)
		}
	}
	// a single default rendition per group passes as it is
	if yt := ytMaster("https://m.example"); !strings.Contains(FilterMaster(yt, 1080), `GROUP-ID="234",NAME="Default",DEFAULT=YES,AUTOSELECT=YES`+"\n") {
		t.Error("changed a default rendition")
	}
}
