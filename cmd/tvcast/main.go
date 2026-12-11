// tvcast shows a FileFin-style page and plays the chosen media on the TV: it starts VLC over
// ADB with a URL that points back at tvcast's relay, which fetches the bytes from FileFin.
//
// Without a config file (or with one missing the TV or FileFin) it starts anyway and its page
// shows only Settings until a save completes it. Saved settings are handed to the running parts
// (apply): no restart, except for the listen address.
//
//	tvcast [-config ~/.config/tvcast/config.json] [-debug]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/xuedi/tvcast/internal/config"
	"github.com/xuedi/tvcast/internal/filefin"
	"github.com/xuedi/tvcast/internal/player"
	"github.com/xuedi/tvcast/internal/relay"
	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
	"github.com/xuedi/tvcast/internal/version"
	"github.com/xuedi/tvcast/internal/web"
	"github.com/xuedi/tvcast/internal/youtube"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tvcast:", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", config.DefaultPath(), "config file (0600)")
	debug := flag.Bool("debug", false, "log every relay request")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println("tvcast", version.Version)
		return nil
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.String(slog.TimeKey, a.Value.Time().Format("2006-01-02 15:04:05"))
			}
			return a
		}}))

	cfg, found, err := config.Load(*path)
	if err != nil {
		return err
	}
	lib := filefin.NewUnset()
	var tvHost atomic.Pointer[string]
	rel := relay.New(lib, log, func(ip string) bool {
		if a := net.ParseIP(ip); a != nil && a.IsLoopback() {
			return true // curl from the machine itself, for checks
		}
		h := tvHost.Load()
		return h != nil && *h != "" && ip == *h
	})
	theTV := &tv.TV{Log: log}
	// The sessions report progress to FileFin; a dry run holds that back too, and logs it.
	sessions := &session.Manager{TV: theTV, Lib: lib, Streams: rel, Log: log}
	play := &player.Player{Lib: lib, TV: theTV, Tickets: rel, Sessions: sessions, Log: log}
	videos := &youtube.Resolver{}
	srv := &web.Server{
		Lib:      lib,
		TV:       theTV,
		Sessions: sessions,
		Player:   play,
		Relay:    rel,
		Videos:   videos,
		Version:  version.Version,
		Log:      log,
		Path:     *path,
	}
	// apply hands settings to every part; at start, and after each save on the settings page.
	apply := func(c *config.Config) {
		src := c.Source() // the first source; more are not used yet
		if err := lib.Set(src.URL, src.Token); err != nil {
			log.Error("filefin: bad URL", "url", src.URL, "err", err)
		}
		h := c.TVHost()
		tvHost.Store(&h)
		theTV.Set(tv.Conf{ADB: c.ADB, Addr: c.TV, Component: c.VLCComponent, DryRun: c.DryRun})
		sessions.SetDryRun(c.DryRun)
		videos.Set(c.YTDLP, c.YouTubeHeight())
		log.Info("tvcast settings", "public_url", c.PublicURL, "tv", c.TV, "source", src.Name, "source_url", src.URL, "dry_run", c.DryRun,
			"ytdlp", c.YTDLP, "youtube_max", c.YouTubeHeight())
	}
	srv.SetConfig(cfg)
	srv.Apply = apply
	apply(cfg)
	sessions.OnEnded = play.Autoplay
	h, err := srv.Handler()
	if err != nil {
		return err
	}

	hs := &http.Server{Addr: cfg.Listen, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	log.Info("tvcast starting", "version", version.Version, "listen", cfg.Listen, "config", *path, "config_found", found)
	if m := cfg.Missing(); len(m) > 0 {
		log.Warn("tvcast is not set up yet: open its page and fill in Settings", "missing", m)
	}
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("tvcast stopped")
	return nil
}
