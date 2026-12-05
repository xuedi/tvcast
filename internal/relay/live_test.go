package relay

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRewritePlaylist(t *testing.T) {
	base, _ := url.Parse("https://zdf.example/hls/live/1/de/high/master.m3u8")
	in := "#EXTM3U\r\n" +
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="TV Ton",URI="/hls/live/1/de/x/4/4.m3u8"` + "\r\n" +
		`#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=1,URI="iframe.m3u8"` + "\n" +
		`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://key"` + "\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1\n/hls/live/1/de/x/3/3.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2\nhttps://cdn2.example:8443/a/b.m3u8?tok=1\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=3\n//cdn3.example/c.m3u8\n" +
		"master720p3200/00219/seg_1.ts\n" +
		"\n" +
		"last.ts" // no newline at the end
	var out strings.Builder
	hosts, err := RewritePlaylist(&out, strings.NewReader(in), base, "/s/T/")
	if err != nil {
		t.Fatal(err)
	}
	want := "#EXTM3U\r\n" +
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="TV Ton",URI="/s/T/u/https/zdf.example/hls/live/1/de/x/4/4.m3u8"` + "\r\n" +
		`#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=1,URI="iframe.m3u8"` + "\n" +
		`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://key"` + "\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1\n/s/T/u/https/zdf.example/hls/live/1/de/x/3/3.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2\n/s/T/u/https/cdn2.example:8443/a/b.m3u8?tok=1\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=3\n/s/T/u/https/cdn3.example/c.m3u8\n" +
		"master720p3200/00219/seg_1.ts\n" +
		"\n" +
		"last.ts"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
	if !slices.Equal(hosts, []string{"https://zdf.example", "https://cdn2.example:8443", "https://cdn3.example"}) {
		t.Errorf("hosts %v", hosts)
	}
}

func TestRewriteLongPlaylist(t *testing.T) {
	base, _ := url.Parse("https://de.example/live/v.m3u8")
	var in strings.Builder
	in.WriteString("#EXTM3U\n")
	for range 6000 {
		in.WriteString("#EXTINF:2,\nv/00219/seg.ts\n")
	}
	var out strings.Builder
	if _, err := RewritePlaylist(&out, strings.NewReader(in.String()), base, "/s/T/"); err != nil || out.String() != in.String() {
		t.Fatalf("a relative playlist changed (%v)", err)
	}
}

// cdn is a fake broadcaster on two hosts: a master on a naming its variant by root path and
// its audio on b by absolute URL; the variant's segments are relative.
func cdn(t *testing.T) (a, b *httptest.Server) {
	t.Helper()
	b = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/audio/a.m3u8":
			w.Header().Set("Content-Type", "application/x-mpegURL")
			io.WriteString(w, "#EXTM3U\n#EXTINF:2,\n1.aac\n")
		case "/audio/1.aac":
			io.WriteString(w, "AAC")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.Close)
	a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,URI=\""+b.URL+"/audio/a.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1\n/hls/v/3.m3u8\n")
		case "/hls/v/3.m3u8":
			w.Header().Set("Content-Type", "application/x-mpegURL")
			io.WriteString(w, "#EXTM3U\n#EXTINF:2,\n85358.ts\n")
		case "/hls/v/85358.ts":
			w.Header().Set("Content-Type", "video/MP2T")
			if r.Header.Get("Range") != "" {
				w.Header().Set("Content-Range", "bytes 0-1/2")
				w.WriteHeader(http.StatusPartialContent)
			}
			io.WriteString(w, "TS")
		case "/moved.m3u8":
			http.Redirect(w, r, b.URL+"/audio/a.m3u8", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.Close)
	return a, b
}

func liveGet(r *Relay, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "192.168.1.34:40000"
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func host(s *httptest.Server) string { return strings.TrimPrefix(s.URL, "http://") }

func TestLiveStreamThroughTheRelay(t *testing.T) {
	a, b := cdn(t)
	r := newRelay(nil)
	id, p, err := r.IssueLive(a.URL + "/live/master.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	if p != "u/http/"+host(a)+"/live/master.m3u8" {
		t.Fatalf("path %q", p)
	}
	pre := "/s/" + id + "/"

	// b is not allowed before a playlist names it
	if w := liveGet(r, pre+"u/http/"+host(b)+"/audio/a.m3u8"); w.Code != http.StatusForbidden {
		t.Errorf("b before it was named: %d", w.Code)
	}
	w := liveGet(r, pre+p)
	if w.Code != 200 || w.Header().Get("Content-Length") != "" {
		t.Fatalf("master: %d %v", w.Code, w.Header())
	}
	body := w.Body.String()
	for _, want := range []string{`URI="` + pre + "u/http/" + host(b) + `/audio/a.m3u8"`, "\n" + pre + "u/http/" + host(a) + "/hls/v/3.m3u8\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("master lacks %q:\n%s", want, body)
		}
	}
	// the variant, its relative segment (with Range), and b's audio, now named
	if w := liveGet(r, pre+"u/http/"+host(a)+"/hls/v/3.m3u8"); !strings.Contains(w.Body.String(), "\n85358.ts\n") {
		t.Errorf("variant: %s", w.Body)
	}
	if w := liveGet(r, pre+"u/http/"+host(a)+"/hls/v/85358.ts", "Range", "bytes=0-1"); w.Code != http.StatusPartialContent || w.Body.String() != "TS" ||
		w.Header().Get("Content-Type") != "video/MP2T" {
		t.Errorf("segment: %d %q %v", w.Code, w.Body, w.Header())
	}
	if w := liveGet(r, pre+"u/http/"+host(b)+"/audio/1.aac"); w.Code != 200 || w.Body.String() != "AAC" {
		t.Errorf("audio on b: %d %q", w.Code, w.Body)
	}
	// a host no playlist named, a non-mirrored path, the wrong client, another ticket
	for path, code := range map[string]int{
		pre + "u/http/example.org/x.ts":   http.StatusForbidden,
		pre + "u/ftp/" + host(a) + "/x":   http.StatusForbidden,
		pre + "api/media/x/file/0":        http.StatusForbidden,
		"/s/0000/u/http/" + host(a) + "/": http.StatusNotFound,
	} {
		if w := liveGet(r, path); w.Code != code {
			t.Errorf("%s: %d, want %d", path, w.Code, code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, pre+p, nil)
	req.RemoteAddr = "192.168.1.99:1"
	ww := httptest.NewRecorder()
	r.ServeHTTP(ww, req)
	if ww.Code != http.StatusForbidden {
		t.Errorf("another client: %d", ww.Code)
	}
	// revoked with the next play
	r.RevokeAll()
	if w := liveGet(r, pre+p); w.Code != http.StatusNotFound {
		t.Errorf("after RevokeAll: %d", w.Code)
	}
}

func TestLiveRedirectGoesToVLCRewritten(t *testing.T) {
	a, b := cdn(t)
	r := newRelay(nil)
	id, _, _ := r.IssueLive(a.URL + "/live/master.m3u8")
	w := liveGet(r, "/s/"+id+"/u/http/"+host(a)+"/moved.m3u8")
	want := "/s/" + id + "/u/http/" + host(b) + "/audio/a.m3u8"
	if w.Code != http.StatusFound || w.Header().Get("Location") != want {
		t.Fatalf("%d %q, want %q", w.Code, w.Header().Get("Location"), want)
	}
	if w := liveGet(r, want); w.Code != 200 {
		t.Errorf("after the redirect: %d", w.Code)
	}
}

func TestPublicStreamsCannotReachLocalAddresses(t *testing.T) {
	a, _ := cdn(t)
	_, err := publicClient.Get(a.URL + "/live/master.m3u8")
	if !errors.Is(err, errBlocked) {
		t.Fatalf("the public client reached a loopback server: %v", err)
	}
	for addr, want := range map[string]bool{"127.0.0.1": true, "192.168.1.34": true, "10.1.2.3": true, "169.254.1.1": true,
		"100.64.0.1": true, "::1": true, "fd00::1": true, "::ffff:192.168.1.1": true, "0.0.0.0": true,
		"8.8.8.8": false, "2a00:1450::1": false} {
		if got := blocked(netip.MustParseAddr(addr)); got != want {
			t.Errorf("blocked(%s) = %v", addr, got)
		}
	}
	if !privateHost("127.0.0.1") || privateHost("8.8.8.8") {
		t.Error("privateHost")
	}
}

func TestIssueLiveRefusesOtherSchemes(t *testing.T) {
	r := New(nil, slog.New(slog.DiscardHandler), nil)
	for _, u := range []string{"ftp://x/y", "file:///etc/passwd", "not a url", "http://"} {
		if _, _, err := r.IssueLive(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
}

func TestProbe(t *testing.T) {
	a, b := cdn(t)
	ctx := t.Context()
	if got, err := Probe(ctx, a.URL+"/live/master.m3u8"); err != nil || got != "HLS, one quality" {
		t.Errorf("master: %q %v", got, err)
	}
	if got, err := Probe(ctx, a.URL+"/moved.m3u8"); err != nil || got != "HLS, one quality" {
		t.Errorf("redirect: %q %v", got, err)
	}
	if got, err := Probe(ctx, a.URL+"/hls/v/85358.ts"); err != nil || !strings.Contains(got, "video/mp2t") {
		t.Errorf("segment: %q %v", got, err)
	}
	if _, err := Probe(ctx, b.URL+"/nope"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("404: %v", err)
	}
	if _, err := Probe(ctx, "ftp://x/y"); err == nil {
		t.Error("ftp accepted")
	}
}

func livePlaylist(n int, disc map[int]bool) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:1000\n#EXT-X-DISCONTINUITY-SEQUENCE:8\n\n")
	b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"k1\"\n")
	for i := range n {
		if disc[i] {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if i == n-200 {
			b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"k2\"\n")
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:2026-12-05T12:00:%02dZ\n#EXTINF:2.000,\n%d.ts\n", i%60, 1000+i)
	}
	return b.String()
}

func TestTrimLive(t *testing.T) {
	in := livePlaylist(5400, map[int]bool{10: true, 5300: true})
	out := TrimLive(in, 5*time.Minute)
	segs := strings.Count(out, "#EXTINF")
	if segs != 150 {
		t.Fatalf("%d segments kept, want 150 (5 min of 2 s)", segs)
	}
	for _, want := range []string{
		"#EXT-X-MEDIA-SEQUENCE:6250\n",                                   // 1000 + 5250 cut
		"#EXT-X-DISCONTINUITY-SEQUENCE:9\n",                              // one discontinuity cut, one kept
		"#EXT-X-KEY:METHOD=AES-128,URI=\"k2\"\n#EXT-X-PROGRAM-DATE-TIME", // the key in force carried over
		"\n6250.ts\n", "\n6399.ts\n", "#EXT-X-TARGETDURATION:2\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("trimmed lacks %q", want)
		}
	}
	if strings.Contains(out, "\n6249.ts") || strings.Count(out, "#EXT-X-DISCONTINUITY\n") != 1 || strings.Contains(out, `"k1"`) {
		t.Error("cut segments, discontinuities or keys left in")
	}
	// the first kept segment is a whole one: its tags come with it
	i := strings.Index(out, "6250.ts")
	if !strings.Contains(out[:i], "#EXTINF:2.000,\n") {
		t.Error("first kept segment lost its EXTINF")
	}
	// unchanged: short, finished, master, and no tags at all
	for name, pl := range map[string]string{
		"short":    livePlaylist(100, nil),
		"finished": livePlaylist(5400, nil) + "#EXT-X-ENDLIST\n",
		"master":   "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv.m3u8\n",
	} {
		if TrimLive(pl, 5*time.Minute) != pl {
			t.Errorf("%s changed", name)
		}
	}
	// no media sequence in the original: one is added
	noSeq := strings.Replace(livePlaylist(400, nil), "#EXT-X-MEDIA-SEQUENCE:1000\n", "", 1)
	if out := TrimLive(noSeq, 5*time.Minute); !strings.HasPrefix(out, "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:250\n") {
		t.Errorf("no sequence added:\n%.200s", out)
	}
	// 9 s segments (arte): at least 5 minutes of them
	arte := strings.ReplaceAll(livePlaylist(300, nil), "#EXTINF:2.000,", "#EXTINF:9.000,")
	if n := strings.Count(TrimLive(arte, 5*time.Minute), "#EXTINF"); n != 34 {
		t.Errorf("arte: %d kept, want 34", n)
	}
}

func TestRelayTrimsLivePlaylists(t *testing.T) {
	big := livePlaylist(5400, nil)
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-mpegURL")
		io.WriteString(w, big)
	}))
	defer a.Close()
	r := newRelay(nil)
	id, p, _ := r.IssueLive(a.URL + "/v/3.m3u8")
	w := liveGet(r, "/s/"+id+"/"+p)
	if n := strings.Count(w.Body.String(), "#EXTINF"); w.Code != 200 || n != 150 {
		t.Fatalf("%d, %d segments", w.Code, n)
	}
}

// akamai answers a playlist asked with a Range 206 and gzipped, asked for it or not (RBB).
func TestRangedPlaylistIsFetchedWhole(t *testing.T) {
	pl := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nhttps://cdn.example/v.m3u8\n"
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-mpegURL")
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Range", "bytes 0-9/10")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "\x1f\x8bgzipped!")
			return
		}
		io.WriteString(w, pl)
	}))
	defer a.Close()
	r := newRelay(nil)
	id, p, _ := r.IssueLive(a.URL + "/m.m3u8")
	w := liveGet(r, "/s/"+id+"/"+p, "Range", "bytes=0-")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/s/"+id+"/u/https/cdn.example/v.m3u8") {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body)
	}
	// a real range still goes up, and an encoding Go did not unpack goes on with the bytes
	w = liveGet(r, "/s/"+id+"/"+p, "Range", "bytes=5-")
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("ranged: %d %v", w.Code, w.Header())
	}
}
