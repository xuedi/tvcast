package filefin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func fake(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "ffpat_test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTokenAndDecode(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ffpat_test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/media/abcdef123456" {
			t.Errorf("path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"abcdef123456","title":"T","files":[{"index":0,"transcode":true}],"continueIndex":0,"continueSeconds":42}`))
	})
	m, err := c.Media(context.Background(), "abcdef123456")
	if err != nil {
		t.Fatal(err)
	}
	f, ok := m.File(0)
	if !ok || !f.Transcode || m.ContinueSeconds != 42 {
		t.Errorf("decoded %+v", m)
	}
}

// FileFin answers an unknown path with its SPA: 200 text/html. That must be an error, not JSON.
func TestHTMLIsNotAnAnswer(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<!doctype html>"))
	})
	_, err := c.Home(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not a FileFin API answer") {
		t.Fatalf("got %v", err)
	}
}

func TestBadIDNeverAsked(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("asked %s", r.URL) })
	if _, err := c.Media(context.Background(), "../state"); err != ErrNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestRawDoesNotFollowRedirects(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-9" {
			t.Errorf("Range %q", r.Header.Get("Range"))
		}
		w.Header().Set("Location", "/api/media/x/file/0/hls/index.m3u8")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	resp, err := c.Raw(context.Background(), "/api/media/x/file/0", "", http.Header{"Range": {"bytes=0-9"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestSearchPassesParameters(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "a b" || r.URL.Query().Get("sort") != "title" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"id":"abcdef123456","title":"A B"}]`))
	})
	ms, err := c.Search(context.Background(), url.Values{"q": {"a b"}, "sort": {"title"}})
	if err != nil || len(ms) != 1 {
		t.Fatalf("%v %v", ms, err)
	}
}

func TestProgress(t *testing.T) {
	var got string
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/media/abcdef123456/progress" ||
			r.Header.Get("Authorization") != "Bearer ffpat_test" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s %v", r.Method, r.URL.Path, r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Progress(context.Background(), "abcdef123456", 3, 754.5, 0, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	if got != `{"duration":0,"event":"checkpoint","file":3,"position":754.5}` {
		t.Errorf("body %s", got)
	}

	c = fake(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad file index", http.StatusBadRequest) })
	if err := c.Progress(context.Background(), "abcdef123456", 99, 1, 0, "stop"); err == nil || !strings.Contains(err.Error(), "bad file index") {
		t.Errorf("err %v", err)
	}
	if err := c.Progress(context.Background(), "../x", 0, 1, 0, "stop"); err != ErrNotFound {
		t.Errorf("bad id: %v", err)
	}
}

func TestLength(t *testing.T) {
	film := &Media{Files: []File{{Index: 0}}, Technical: []Pair{{"Video", "h264"}, {"Duration", "1:09:13"}}}
	if got := film.Length(0); got != 4153000 {
		t.Errorf("film %d", got)
	}
	series := &Media{Files: []File{{Index: 0}, {Index: 1}}, Technical: film.Technical}
	if got := series.Length(0); got != 0 {
		t.Errorf("series %d: technical is one file's, not every file's", got)
	}
	for _, v := range []string{"", "12", "1:x:00", "-1:00", "1:2:3:4"} {
		if hms(v) != 0 {
			t.Errorf("hms(%q) = %d", v, hms(v))
		}
	}
	if hms("9:13") != 553000 {
		t.Error("m:ss")
	}
}

func TestSubtitlePreference(t *testing.T) {
	var got []string
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		w.WriteHeader(http.StatusNoContent)
	})
	ctx := context.Background()
	if err := c.SetSubtitle(ctx, "abcdef123456", "en"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetSubtitle(ctx, "abcdef123456", ""); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"en-US", "abcdefghi", "e n"} {
		if err := c.SetSubtitle(ctx, "abcdef123456", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	want := []string{`POST /api/media/abcdef123456/subtitle {"subtitle":"en"}`, `POST /api/media/abcdef123456/subtitle {"subtitle":""}`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s", strings.Join(got, "\n"))
	}
}

func TestSubtitleFile(t *testing.T) {
	body, ctype := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHi\n", "text/vtt; charset=utf-8"
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/media/abcdef123456/file/3/sub/1" {
			t.Errorf("path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", ctype)
		io.WriteString(w, body)
	})
	b, err := c.SubtitleFile(context.Background(), "abcdef123456", 3, 1)
	if err != nil || string(b) != body {
		t.Fatalf("got %q, %v", b, err)
	}
	ctype = "text/html"
	if _, err := c.SubtitleFile(context.Background(), "abcdef123456", 3, 1); err == nil {
		t.Error("HTML taken as a subtitle")
	}
	ctype, body = "text/vtt", strings.Repeat("x", MaxSubtitle+1)
	if _, err := c.SubtitleFile(context.Background(), "abcdef123456", 3, 1); err == nil {
		t.Error("a subtitle over 1 MiB taken")
	}
}

func TestSubtitleDecode(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"abcdef123456","subtitle":"en","files":[{"index":0,"subtitles":[{"index":0,"lang":"","label":"","flags":[]},{"index":1,"lang":"en","label":"English","flags":["forced"]}]}]}`))
	})
	m, err := c.Media(context.Background(), "abcdef123456")
	if err != nil {
		t.Fatal(err)
	}
	subs := m.Files[0].Subtitles
	if m.Subtitle != "en" || subs[0].Language() != "und" || subs[0].Forced() || !subs[1].Forced() || subs[1].Language() != "en" {
		t.Errorf("decoded %+v", m)
	}
}

func TestUnsetAndSet(t *testing.T) {
	c := NewUnset()
	if _, err := c.Categories(context.Background()); !errors.Is(err, ErrNoSource) {
		t.Fatalf("unset: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ffpat_new" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	if err := c.Set(srv.URL+"/", "ffpat_new"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Categories(context.Background()); err != nil {
		t.Fatalf("after Set: %v", err)
	}
	c.Set("", "")
	if _, err := c.Raw(context.Background(), "/x", "", nil); !errors.Is(err, ErrNoSource) {
		t.Fatalf("unset again: %v", err)
	}
}

func TestVerify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer good":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`[{"id":1}]`))
		case "Bearer html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html>`))
		default:
			http.Error(w, "no", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := Verify(ctx, srv.URL, "good"); err != nil {
		t.Errorf("good: %v", err)
	}
	if err := Verify(ctx, srv.URL, "bad"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("bad token: %v", err)
	}
	if err := Verify(ctx, srv.URL, "html"); err == nil || !strings.Contains(err.Error(), "not a FileFin") {
		t.Errorf("html: %v", err)
	}
	if err := Verify(ctx, "", "good"); err == nil {
		t.Error("no URL accepted")
	}
}
