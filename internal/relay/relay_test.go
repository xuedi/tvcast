package relay

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeUp struct {
	path string
	hdr  http.Header
	resp func() *http.Response
}

func (f *fakeUp) Raw(_ context.Context, path, _ string, hdr http.Header) (*http.Response, error) {
	f.path, f.hdr = path, hdr
	return f.resp(), nil
}

func answer(status int, hdr http.Header, body string) func() *http.Response {
	return func() *http.Response {
		if hdr == nil {
			hdr = http.Header{}
		}
		return &http.Response{StatusCode: status, Header: hdr, Body: io.NopCloser(strings.NewReader(body))}
	}
}

func serve(r *Relay, path string, hdr http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "192.168.1.34:40000"
	for k, v := range hdr {
		req.Header[k] = v
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func newRelay(up Upstream) *Relay {
	return New(up, slog.New(slog.DiscardHandler), func(ip string) bool { return ip == "192.168.1.34" })
}

func TestDirectFileWithRange(t *testing.T) {
	up := &fakeUp{resp: answer(206, http.Header{"Content-Range": {"bytes 0-3/10"}, "Content-Type": {"video/mp4"}, "Set-Cookie": {"x"}}, "abcd")}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 2)
	w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/2", http.Header{"Range": {"bytes=0-3"}})
	if w.Code != 206 || w.Body.String() != "abcd" || w.Header().Get("Content-Range") != "bytes 0-3/10" {
		t.Fatalf("got %d %q %v", w.Code, w.Body, w.Header())
	}
	if w.Header().Get("Set-Cookie") != "" {
		t.Error("passed a header it should not")
	}
	if up.path != "/api/media/abcdef123456/file/2" || up.hdr.Get("Range") != "bytes=0-3" {
		t.Errorf("upstream got %q %v", up.path, up.hdr)
	}
}

func TestRedirectToHLSIsRewritten(t *testing.T) {
	up := &fakeUp{resp: answer(307, http.Header{"Location": {"/api/media/abcdef123456/file/0/hls/index.m3u8"}}, "")}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 0)
	w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil)
	if w.Code != 307 || w.Header().Get("Location") != "/s/"+id+"/api/media/abcdef123456/file/0/hls/index.m3u8" {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestRedirectElsewhereIsRefused(t *testing.T) {
	for _, loc := range []string{"/api/media/other/file/0", "https://evil.example/x", "../../state"} {
		up := &fakeUp{resp: answer(307, http.Header{"Location": {loc}}, "")}
		r := newRelay(up)
		id := r.Issue("abcdef123456", 0)
		if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil); w.Code != http.StatusBadGateway {
			t.Errorf("%s: got %d", loc, w.Code)
		}
	}
}

func TestHLSSegmentsPass(t *testing.T) {
	up := &fakeUp{resp: answer(200, nil, "ts")}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 0)
	for _, p := range []string{"hls/index.m3u8", "hls/seg12.ts"} {
		if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0/"+p, nil); w.Code != 200 {
			t.Errorf("%s: got %d", p, w.Code)
		}
	}
}

func TestPathsOutsideTheTicket(t *testing.T) {
	up := &fakeUp{resp: func() *http.Response { t.Error("asked upstream"); return answer(200, nil, "")() }}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 0)
	for _, p := range []string{
		"/s/" + id + "/api/media/abcdef123456/file/1",
		"/s/" + id + "/api/media/abcdef123456/poster",
		"/s/" + id + "/api/media/abcdef123456/file/0/hls/../../1",
		"/s/" + id + "/api/media/abcdef123456/file/0/sub/0",
		"/s/" + id + "/api/home",
	} {
		if w := serve(r, p, nil); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d", p, w.Code)
		}
	}
	if w := serve(r, "/s/nope/api/media/abcdef123456/file/0", nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown ticket: got %d", w.Code)
	}
}

func TestOnlyTheTV(t *testing.T) {
	r := newRelay(&fakeUp{resp: answer(200, nil, "")})
	id := r.Issue("abcdef123456", 0)
	req := httptest.NewRequest(http.MethodGet, "/s/"+id+"/api/media/abcdef123456/file/0", nil)
	req.RemoteAddr = "192.168.1.50:1"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d", w.Code)
	}
	if info, _ := r.Info(id); info.Fetched || info.RefusedFrom != "192.168.1.50" {
		t.Errorf("info %+v: the refused address is not noted", info)
	}
	serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil) // the TV itself
	if info, _ := r.Info(id); !info.Fetched {
		t.Errorf("info %+v: the TV's fetch is not noted", info)
	}
	if info, _ := r.Info(r.Issue("abcdef123456", 1)); info.Fetched || info.RefusedFrom != "" {
		t.Errorf("a new ticket starts with %+v", info)
	}
}

func TestExpiryAndRevoke(t *testing.T) {
	r := newRelay(&fakeUp{resp: answer(200, nil, "")})
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	id := r.Issue("abcdef123456", 0)
	now = now.Add(Idle - time.Minute)
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil); w.Code != 200 {
		t.Fatalf("in use: %d", w.Code)
	}
	now = now.Add(Idle - time.Minute) // still alive: the use above renewed it
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil); w.Code != 200 {
		t.Fatalf("renewed: %d", w.Code)
	}
	now = now.Add(Idle + time.Minute)
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil); w.Code != 404 {
		t.Fatalf("expired: %d", w.Code)
	}
	id = r.Issue("abcdef123456", 0)
	r.RevokeAll()
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0", nil); w.Code != 404 {
		t.Fatalf("revoked: %d", w.Code)
	}
	old, keep := r.Issue("abcdef123456", 0), r.Issue("abcdef123456", 0)
	r.Keep(keep)
	if w := serve(r, "/s/"+old+"/api/media/abcdef123456/file/0", nil); w.Code != 404 {
		t.Fatalf("not kept: %d", w.Code)
	}
	if w := serve(r, "/s/"+keep+"/api/media/abcdef123456/file/0", nil); w.Code != 200 {
		t.Fatalf("kept: %d", w.Code)
	}
}

func TestSegmentNotReadyIsRetried(t *testing.T) {
	n := 0
	up := &fakeUp{resp: func() *http.Response {
		n++
		if n < 3 {
			return answer(503, nil, "segment unavailable")()
		}
		return answer(200, nil, "ts")()
	}}
	r := newRelay(up)
	r.retry = time.Millisecond
	id := r.Issue("abcdef123456", 0)
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0/hls/seg300.ts", nil); w.Code != 200 || n != 3 {
		t.Fatalf("got %d after %d asks", w.Code, n)
	}
	n = 0 // a playlist or a file is asked once, its 503 passed on
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0/hls/index.m3u8", nil); w.Code != 503 || n != 1 {
		t.Fatalf("playlist: got %d after %d asks", w.Code, n)
	}
}

func TestSegmentWaitEnds(t *testing.T) {
	up := &fakeUp{resp: answer(503, nil, "")}
	r := newRelay(up)
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	r.now = func() time.Time { now = now.Add(10 * time.Second); return now }
	r.retry = time.Millisecond
	id := r.Issue("abcdef123456", 0)
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/0/hls/seg1.ts", nil); w.Code != 503 {
		t.Fatalf("got %d", w.Code)
	}
}

// FileFin's playlist (transcode/hls.go): every segment up front, then #EXT-X-ENDLIST.
const vod = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n" +
	"#EXTINF:6.000,\nseg0.ts\n#EXTINF:6.000,\nseg1.ts\n#EXTINF:2.345,\nseg2.ts\n#EXT-X-ENDLIST\n"

func TestPlaylistLength(t *testing.T) {
	if got := PlaylistLength(vod); got != 14345 {
		t.Errorf("sum %d", got)
	}
	if got := PlaylistLength(strings.Replace(vod, "#EXT-X-ENDLIST\n", "", 1)); got != 0 {
		t.Errorf("a list that may grow: %d", got)
	}
	if got := PlaylistLength("#EXTM3U\n#EXT-X-ENDLIST\n"); got != 0 {
		t.Errorf("empty: %d", got)
	}
}

func TestInfoFromThePlaylist(t *testing.T) {
	up := &fakeUp{resp: answer(200, http.Header{"Content-Type": {"application/vnd.apple.mpegurl"}}, vod)}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 1)
	w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/1/hls/index.m3u8", nil)
	if w.Code != 200 || w.Body.String() != vod {
		t.Fatalf("the playlist changed on the way: %d %q", w.Code, w.Body)
	}
	if got, ok := r.Info(id); !ok || got.Length != 14345 || got.EOF {
		t.Errorf("info %+v %v", got, ok)
	}
	if _, ok := r.Info("nope"); ok {
		t.Error("an unknown ticket has info")
	}
}

func TestInfoEOF(t *testing.T) {
	up := &fakeUp{}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 2)
	path := "/s/" + id + "/api/media/abcdef123456/file/2"
	get := func(cr string) {
		up.resp = answer(206, http.Header{"Content-Range": {cr}}, "xx")
		serve(r, path, nil)
	}
	get("bytes 0-1/10")
	if eof(r, id) {
		t.Error("the start is not the end")
	}
	get("bytes 8-9/10") // read to the last byte
	if !eof(r, id) {
		t.Error("the end not seen")
	}
	get("bytes 2-3/10") // a seek back: the latest read is mid-file again
	if eof(r, id) {
		t.Error("a later read mid-file kept eof")
	}
	get("bytes 8-9/10")
	up.resp = answer(416, nil, "") // VLC probing past the end changes nothing
	serve(r, path, nil)
	if !eof(r, id) {
		t.Error("a 416 probe cleared eof")
	}
}

func eof(r *Relay, id string) bool { i, _ := r.Info(id); return i.EOF }

// byPath answers each upstream path by its last element.
type byPath map[string]func() *http.Response

func (b byPath) Raw(_ context.Context, p, _ string, _ http.Header) (*http.Response, error) {
	return b[p[strings.LastIndex(p, "/")+1:]](), nil
}

const ffPlaylist = "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:6.0,\nseg0.ts\n#EXTINF:6.0,\nseg1.ts\n#EXT-X-ENDLIST\n"

func TestSegmentStarts(t *testing.T) {
	got := SegmentStarts(ffPlaylist)
	if len(got) != 2 || got["seg0.ts"] != 0 || got["seg1.ts"] != 540000 {
		t.Errorf("%v", got)
	}
}

func TestFileFinSegmentsMoveToPlaylistTime(t *testing.T) {
	plain := string(bytes.Repeat([]byte{0x47, 0x01, 0x00, 0x11}, tsPacket/4))
	seg := func(at uint64) string { return string(tsPES(at+126000, at+126000, int64(at)+63000)) + plain }
	up := byPath{
		"index.m3u8": answer(200, http.Header{"Content-Type": {"application/vnd.apple.mpegurl"}}, ffPlaylist),
		"seg0.ts":    answer(200, nil, seg(0)),
		"seg1.ts":    answer(200, nil, seg(540000)),
	}
	r := newRelay(up)
	id := r.Issue("abcdef123456", 3)
	base := "/s/" + id + "/api/media/abcdef123456/file/3/hls/"
	serve(r, base+"index.m3u8", nil)
	for _, c := range []struct {
		seg string
		at  uint64
	}{{"seg1.ts", 540000}, {"seg0.ts", 0}} { // the first asked for is a later one: a resumed play
		w := serve(r, base+c.seg, nil)
		b := w.Body.Bytes()
		if w.Code != 200 || len(b) != 2*tsPacket || pesTime(b[12+9:]) != c.at || pcrOf(b) != c.at || !bytes.Equal(b[tsPacket:], []byte(plain)) {
			t.Errorf("%s: %d, %d bytes, pts %d pcr %d", c.seg, w.Code, len(b), pesTime(b[12+9:]), pcrOf(b))
		}
	}
}

func TestFileFinSegmentsAlreadyAtZeroPass(t *testing.T) {
	in := string(tsPES(0, 0, 0))
	r := newRelay(byPath{
		"index.m3u8": answer(200, nil, ffPlaylist),
		"seg0.ts":    answer(200, nil, in),
	})
	id := r.Issue("abcdef123456", 3)
	serve(r, "/s/"+id+"/api/media/abcdef123456/file/3/hls/index.m3u8", nil)
	if w := serve(r, "/s/"+id+"/api/media/abcdef123456/file/3/hls/seg0.ts", nil); w.Body.String() != in {
		t.Error("a stream at the playlist's time was changed")
	}
}
