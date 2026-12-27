<p align="center">
  <img src="assets/tvcast.svg" width="160" alt="tvcast, a phone sending a play signal to a TV">
</p>

<h1 align="center">tvcast</h1>

<p align="center">
  <a href="https://github.com/xuedi/tvcast/releases"><img src="https://img.shields.io/badge/version-0.10.0-9141ac.svg" alt="Version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-EUPL_v1.2-9141ac.svg" alt="License"></a>
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.25+-9141ac.svg" alt="Go"></a>
  <img src="https://img.shields.io/badge/deps-stdlib_only-9141ac.svg" alt="Standard library only">
</p>

<p align="center"><b>Play your FileFin library on the TV, from your phone. The TV stays offline.</b><br>
Pick a film or an episode on a page on your phone; tvcast starts VLC on the TV over ADB<br>
and streams the bytes from FileFin through itself. Pause, seek, next episode, subtitles, live TV, YouTube.<br>
One Go binary next to adb. No app on the TV, no account, no database.</p>

---

Smart TVs want the internet: an account, an app store, and somebody listening to what you watch.
If your films and series are already on a [FileFin](https://github.com/xuedi/FileFin) server,
the TV needs none of that. It needs a player and a way to be told what to play. tvcast is that
remote control and that pipe: VLC on the TV plays a URL that points at tvcast, tvcast fetches the
bytes from FileFin with its token, and the TV talks to nothing but tvcast. Block the TV's
internet in your router and everything still works.

## Why tvcast

- **The TV never needs the internet.** VLC plays from tvcast on your LAN; tvcast is the only
  machine that talks to FileFin and to the broadcasters.
- **Nothing to install on the TV** but VLC. tvcast drives it with ADB over the network: the
  same `am start` and key events a developer would type.
- **A page made for a phone.** FileFin's home rows (continue, favourites, recently added,
  unwatched), its categories, search, a media page with **Resume** and **From start**, and a
  remote strip at the thumb: play/pause, +-30 s, +-5 min, volume, stop, TV on.
- **FileFin stays in the loop.** Progress goes back to FileFin like from its own player (every
  30 s, pause, stop, the end), so its "Continue" row and "watched" marks stay right on every
  device. Nothing is reported before two minutes of playing: a mis-tap does not move "Continue".
- **Episodes in a row.** Next episode on the remote, and "then the next episodes by themselves",
  up to three, only after an episode ended by itself.
- **Subtitles.** FileFin's sidecars in the language FileFin remembers for the item, switched in
  place while playing; short ones get a little more time to read.
- **Live TV.** Add a channel as a title and a stream URL (HLS or a plain stream); tvcast relays
  it to the TV, rewriting the playlists so the TV still talks only to tvcast. A preset button
  adds the German public channels in one go. The remote switches between a channel's audio
  tracks (clear speech, audio description, original language).
- **YouTube.** Paste a link, or press the TV button that the
  [tvcast-firefox](https://github.com/xuedi/tvcast-firefox) add-on puts on YouTube's player:
  [yt-dlp](https://github.com/yt-dlp/yt-dlp) finds the stream, tvcast passes it on, the TV stays
  offline. See [docs/youtube.md](docs/youtube.md).
- **Set up on a page.** Freshly installed, tvcast shows only its Settings page, with help texts,
  the ADB how-to and Verify buttons for FileFin, the TV and VLC. Saved settings apply at once.
- **Says why the TV does not answer.** Switched off, ADB debugging off after an update, the key
  not accepted, VLC missing, or VLC started but never fetching the stream: the page names it
  and gives the steps ([docs/tv-setup.md](docs/tv-setup.md#when-the-tv-does-not-answer)).
- **Small.** One static binary, the Go standard library only, server-rendered pages with one
  small script that everything works without, one JSON config file.

## How it works

```
 phone ──── page ────▶ tvcast ──── adb: am start VLC <url> ────▶ TV
                         ▲                                      │
                         │◀──────── VLC: GET /s/<ticket>/… ─────┘
                         │
                         └──── GET with the token ────▶ FileFin
```

1. You press **Play** on the page. tvcast makes a **ticket**, a random path bound to that one
   file, and starts VLC on the TV with `http://<tvcast>/s/<ticket>/api/media/<id>/file/<n>`, the
   title, the resume position and the subtitle.
2. VLC fetches that URL from tvcast. The relay passes the request on to FileFin with the token
   and streams the answer through without buffering: ranges for seeking, FileFin's HLS when it
   transcodes. It answers only the TV's address, and the next play or a Stop ends the ticket.
3. A **session** follows the play by reading VLC's media session over ADB every few seconds,
   reports the progress to FileFin, and starts the next episode when you asked for that.

FileFin does the transcoding; tvcast only passes bytes, so a small ARM box is enough.
More in [docs/architecture.md](docs/architecture.md).

## Requirements

- A **FileFin** server and a personal access token from it (minted in FileFin's Settings).
- A **TV with ADB over the network** and **VLC** installed: Fire TV / Fire OS is tested (Fire OS 8
  with VLC 3.7); Android TV and Google TV should work the same way. TVs that only offer
  "wireless debugging" with a pairing code are not supported yet.
  See [docs/tv-setup.md](docs/tv-setup.md).
- A **Linux box on the same LAN** that is always on (a Raspberry Pi or any small ARM board does),
  with `adb` (Debian and Ubuntu: `android-tools-adb`; Arch: `android-tools`).

## Install

Download the binary for your machine from the
[releases](https://github.com/xuedi/tvcast/releases) (linux amd64, arm64, armv7), check it against
`SHA256SUMS`, and run it as a user service:

```bash
install -Dm755 tvcast-0.10.0-linux-arm64 ~/.local/bin/tvcast
curl -fsSLo tvcast.service https://raw.githubusercontent.com/xuedi/tvcast/main/packaging/systemd/tvcast.service
install -Dm644 tvcast.service ~/.config/systemd/user/tvcast.service
systemctl --user daemon-reload && systemctl --user enable --now tvcast
loginctl enable-linger "$USER"   # keep it running without a login session
```

Or build it yourself: `go install github.com/xuedi/tvcast/cmd/tvcast@latest` (Go 1.25+).

Then open `http://<that box>:8096/` and fill in **Settings**: the TV's address, the address the
TV reaches tvcast at, your FileFin URL and token. **Verify** checks each part; the first save
starts tvcast. The TV asks once to accept this machine's ADB key.

The settings live in `~/.config/tvcast/config.json` (mode 0600, it holds the token).
[docs/configuration.md](docs/configuration.md) lists every key; `config.example.json` is a start.

```
tvcast [-config ~/.config/tvcast/config.json] [-debug] [-version]
```

## Security

tvcast is a **LAN tool without a login**, like most things on a home network that only
remote-control a device. Keep it there: **never make it reachable from the internet.**

- Anyone who reaches the page can play, stop and change the settings. Guests on your Wi-Fi too.
- Every POST is refused from other sites (`http.CrossOriginProtection`), so a web page cannot
  press Play or save settings through a browser on your network.
- The FileFin token never reaches a browser: its field stays empty, and a new FileFin URL needs
  the token typed again, so the stored token never goes to another server.
- The stream path `/s/` answers only the TV's address (and loopback), and a ticket only the one
  file or channel it was made for. For live channels it fetches only the hosts that channel's
  own playlists name, and no private address unless the channel itself is on your LAN. For a
  YouTube video only YouTube's own hosts.
- `/api/youtube`, the browser add-on's way in, is the one route open to another origin, and only
  to a browser add-on's: a web page cannot start a play through it.

## Works well with armdash

[armdash](https://github.com/xuedi/armdash), the single-binary home server dashboard, can show
tvcast in its navbar as a **proxy link**: armdash serves tvcast's page from its own origin, over
its own TLS and behind its login if it has one. (The TV still plays from tvcast directly, so
tvcast keeps listening on the LAN.) Every link and redirect in tvcast is
relative and one level deep, so it works under armdash's `/x/<id>/` path without any setting.

On armdash's Settings page add a link, or in its env file:

```
AD_LINKS=tv
AD_LINK_TV_TITLE=TV
AD_LINK_TV_URL=http://127.0.0.1:8096
AD_LINK_TV_MODE=proxy
```

The same holds behind any reverse proxy that strips a path prefix.

## Live channels

Settings has a **Live channels** box: a title and a stream URL per row, Verify, reorder, remove,
and a preset button. The **Live** page then has one big button per channel. A live play has no
pause or seeking: Stop, and start the channel again. Streams that need a login, cookies or DRM do
not play. See [docs/live-channels.md](docs/live-channels.md).

## YouTube

Install yt-dlp and Deno next to tvcast, set the yt-dlp program in Settings' **YouTube** box, and
a **YouTube** link appears next to *Live*. Keep yt-dlp up to date: YouTube changes often. In
Firefox, the [tvcast-firefox](https://github.com/xuedi/tvcast-firefox) add-on sends the video you
are watching. See [docs/youtube.md](docs/youtube.md).

## Development

```bash
just check     # gofmt, vet, remote.js syntax (when node is there), tests, the arm64 build
just run       # with ~/.config/tvcast/config.json; "dry_run": true leaves the TV alone
just build     # a static binary for this machine in dist/
just release   # the release binaries and SHA256SUMS in dist/
```

Standard library only. `just run -config /tmp/tvcast-test.json` keeps a test setup apart from your
own; with `"dry_run": true` the ADB commands are logged instead of run, so the page can be tried
without a TV (and without disturbing whoever is watching it).

## License

[EUPL v1.2](LICENSE)
