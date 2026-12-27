# Architecture

How tvcast is built, for anyone changing it. The user-facing side is in the
[README](../README.md) and the other pages here.

## Principles

- **One static binary, the Go standard library only.** A dependency needs a good reason.
- **Server-rendered pages.** `html/template`, one stylesheet, and one small script
  (`static/remote.js`) for the remote; every page works without it. Templates, CSS and script are
  embedded in the binary.
- **FileFin is the library.** tvcast keeps no catalogue, metadata or copies of media; it asks
  FileFin every time. The one thing it keeps is the list of live channels in the config.
- **The TV never needs the internet.** It talks only to tvcast. The relay fetches only FileFin
  files and the hosts a configured channel's own playlists name.
- **tvcast passes bytes; it does not transcode.** FileFin does that. The changes made on the
  way are to timestamps, in place: a YouTube segment's move 10 s later
  ([youtube.md](youtube.md)), a FileFin transcode's to the playlist's time (*Subtitles*).
- **Every action on the TV is one a person asked for** on the page, or switched on for this play
  (the next episodes by themselves, at most three). Every one is logged with the command and the
  TV's answer.

## Packages

```
cmd/tvcast          main: flags, logging, the config, wiring, the HTTP server
internal/config     config.json: load, check, tidy, save (0600); the channel presets
internal/filefin    the FileFin client: token only, JSON checked, media, progress, subtitles
internal/relay      /s/<ticket>/...: the stream path VLC plays from; live and video tickets, playlists
internal/tv         ADB: play, stop, keys, volume, subtitle files, the state VLC reports, Verify
internal/session    a play followed until it ends: progress to FileFin, the end, autoplay's cue
internal/player     plays on the TV: a file, a channel, a YouTube video, next, autoplay, stop, a subtitle switch
internal/youtube    yt-dlp: a link read, the video's stream found, errors in plain words
internal/web        the pages and the remote, Settings, the Live and YouTube pages, /api/youtube
internal/check      the result of a check on the Settings page
internal/version    the version /healthz answers
```

`web` depends on `player`, which depends on `filefin`, `relay` (as tickets), `session` and `tv`.
Each depends on the others through small interfaces, so the tests use fakes: a fake FileFin, a
fake TV, fake tickets and sessions.

## A play, from the button to the end

1. **`POST /play`** (`web/play.go`) reads the media from FileFin and asks
   `player.Play(media, file, position, autoplay, subtitle language)`.
2. **The player** ends the last session (one more read, so its stop report has VLC's position),
   revokes every ticket (the TV plays one thing), issues a new **ticket** for this one file, puts
   the subtitle on the TV (below), and has the TV start VLC on
   `<public_url>/s/<ticket>/api/media/<id>/file/<n>` (plus `/hls/index.m3u8` when FileFin
   transcodes the file). Then it starts a **session**.
3. **The TV** (`tv.Play`) sends one `adb shell` line: `input keyevent WAKEUP; am start -a
   android.intent.action.VIEW -d '<url>' -t '<mime>' -n '<vlc component>' --es title '<title>'
   --el position <ms>` (and `--es subtitles_location '<path>'`). Every argument is single-quoted:
   `adb shell` hands the TV's shell one line, which splits it again. `adb connect` runs before
   every action; it is cheap when connected and brings the TV back after a restart of either side.
   When the TV does not do it, the error is a `tv.Problem` where adb's answer names the cause
   (below).
4. **VLC fetches the URL from the relay**, which adds the token and streams FileFin's answer
   through.
5. **The session** reads VLC's state every 10 s (every 2 s in the last minute of a known length),
   reports progress to FileFin, and ends when VLC stops, closes or shows another title.

## The relay

`/s/<ticket>/api/media/<id>/file/<n>` and the HLS files under it; nothing else under a ticket
passes (no poster, no other file, no `..`).

- **Tickets** are 128 random bits bound to one media file, held in memory. They die after 4 hours
  unused, and the next play or a Stop revokes them all. A restart forgets them.
- **Only the TV's address and loopback** may use the relay; others get 403.
- **What passes**: `Range`, `If-Range`, `If-Modified-Since`, `If-None-Match` up; status,
  `Content-Type`, `Content-Length`, `Content-Range`, `Accept-Ranges`, `Last-Modified`, `ETag`,
  `Cache-Control`, `Retry-After` down; the body copied straight through.
- **FileFin's quirks**: its 307 to HLS names an absolute path, which the relay rewrites under the
  ticket; a segment FileFin has not made yet (after a seek) answers 503, and the relay asks again
  once a second for up to 30 s, because VLC gives up where FileFin's own clients retry. VLC probes
  past the end of a file and gets 416: routine.
- **FileFin's segments move to the playlist's time** (`shift.go`): the first whole segment the
  TV asks for gives the amounts (its earliest PES timestamp and PCR against where the playlist
  puts it), and every segment of the play moves by them in place. A stream already there passes
  unchanged. Why: *Subtitles*.
- **What it notes for the session**, without reading the media: an HLS file's length (the sum of
  the playlist's `#EXTINF`), whether a direct file was last read through to its last byte,
  whether the TV asked for the stream at all, and the last other address that asked for it and
  was refused (logged once per ticket and address).
- **Live tickets**: see [live-channels.md](live-channels.md).
- **Video tickets** (YouTube): live tickets limited to YouTube's hosts, with the HLS master cut
  to H.264 up to the highest quality and the segments' timestamps moved 10 s later; see
  [youtube.md](youtube.md).

## Sessions: progress and the end

Reported like FileFin's own player, `POST /api/media/{id}/progress` with
`{file, position, duration, event}`:

| Event | When |
|---|---|
| `checkpoint` | every 30 s of playing |
| `pause` | playing to paused |
| `stop` | Stop, Back, VLC closed, another title, a new play, the TV unread for 10 minutes |
| `ended` | the end of the file |

- **Nothing before 2 minutes of playing**, so a mis-tap or a short look does not move FileFin's
  "Continue". Nothing at all in a dry run.
- **Telling an end apart.** A natural end, `MEDIA_STOP` and `BACK` all leave VLC at "stopped,
  position 0", but the stopped state's timestamp says when it stopped. The last playing snapshot
  carried forward to that moment is where it stopped (`tv.EndPosition`). With a known length,
  an end position within 10 s of it is the end. Without one (a direct episode file), the relay's
  "read to the last byte" is. A Stop pressed on the page is always a stop.
- **The length** comes only from FileFin: the HLS playlist, or a film's technical duration.
  Without one a report carries `duration: 0`, which moves FileFin's pointer but marks a file
  watched only through `ended`.
- **Never started**: VLC did not show the title within a minute. The session keeps why, from
  the relay's notes (`session.Unplayed`): nothing fetched, fetched from another address than the
  TV's, or fetched and not played. The remote page and the now line show it until the next play.
- **Autoplay**: after an `ended` (never a Stop) the session manager calls `player.Autoplay`, which
  starts the next file in FileFin's episode order unless VLC already plays something else; at
  most three in a row without a press.

## When the TV does not answer

`internal/tv/problem.go` keeps the causes, each with a title and the steps, used by the pages and
by Verify alike: the TV unreachable, ADB debugging off, the key not accepted, a connection gone
offline, VLC missing, adb missing (the table in [tv-setup.md](tv-setup.md)). They are read from
adb's own answer to `connect` and from adb's own lines (`error:`, `adb:`) of a failed `shell`,
never from the output of a command on the TV; `am start`'s "Activity class does not exist" is
VLC missing. A connect ended by tvcast's own time limit (an address on another network takes
adb over two minutes) is the TV not answering.

- **One automatic fix**: a shell answered `device offline` gets `adb disconnect`, one more
  connect, and the line once more. Nothing else is retried, woken or restarted.
- **The page**: a redirect carries `problem=<cause>&detail=<adb's line>` (an unknown cause shows
  nothing); the layout shows the box with a link to `settings#tv`. The script's answer stays 502,
  its body the title and the first step. The now line shows "TV: <title>".
- **Verify** drops a connection whose key the TV has not accepted, so the next Verify connects
  anew and the TV asks again; the actions never do (the now line reads every 5 s, and would put
  up a prompt each time).

## Now playing and the remote

- **One read** (`tv.State`): `dumpsys media_session; cat /proc/uptime; dumpsys audio | grep -A6
  STREAM_MUSIC`, about 0.1 s, cached 2 s so several phones share it. VLC's session gives state
  (3 playing, 2 paused, 1 stopped), the title tvcast sent, and a position snapshot taken at
  `updated`; the live position is `position + (uptime - updated) * speed`.
- **Keys** are a fixed list (`tv.Keys`); the page sends a name, never a key code. Seeking is VLC's
  10 s jump key repeated. **Media keys are sent only while VLC plays or is paused**: otherwise VLC
  is still the TV's last media-button receiver and a key could start its last stream.
- **Volume** is set in one call (`cmd media_session volume --stream 3 --set N --show`): every
  `input keyevent` starts a Java program on the TV and takes 1-2 s, so the page counts the
  presses and sends the result once.

## Subtitles

VLC for Android takes a subtitle only as a **file path** (`--es subtitles_location`); a URL
fails. So the player fetches FileFin's WebVTT sidecar and `tv.Push` puts it into
`/data/local/tmp/tvcast/` (adb's scratch space: VLC has no storage permission, but opens a
world-readable file there by its path under SELinux). At most one file is ever there; Stop
empties the folder.

- **The pick rule** is FileFin's player's: the first sidecar in the language that is not forced,
  else the first forced one. The language comes from FileFin (remembered per item) or the page's
  select; a changed choice is stored back in FileFin.
- **A switch while playing** sends the same file on a new ticket at the live position: VLC
  switches in place on a new URL. Not within 10 s of the last play or switch: VLC still opening
  the last one then restarts the file at 0:00. It is not a new session.
- **A failure never stops a play**: it plays without, and the page says why.
- **Reading time** (`LengthenVTT`, on unless `keep_cue_times`): a cue stays up half a second
  after the speech, at least 1.2 s and long enough for 15 characters a second, at most 7 s, and
  ends 0.12 s before the next cue starts. Its start never moves and it never gets shorter; a cue
  overlapping the next on purpose (a sign over speech) stays as it is. These are the usual rules
  of subtitle style guides and editors; players only show what the file says.
- **Transcoded files** (HLS): FileFin's MPEG-TS segments start their PES timestamps at 1.4 s and
  their PCR at 0.7 s (ffmpeg's mux delay), while the playlist counts from 0. VLC hands a
  sidecar's cues over by the playlist's time but shows them on the stream's timestamps, so each
  cue came up to 1.4 s late (minus what VLC had read ahead) and still ended on time: a 2 s cue
  showed for 0.7 to 1.4 s on a Fire TV. The relay moves the segments' timestamps to the
  playlist's time (*The relay*), as `-muxdelay 0` would have written them; then both clocks agree
  and the cue keeps its time (1.7 to 1.9 s of 2 s measured, the rest being screenshots' grain).
  The sidecar passes with the file's times.

## Settings

`web/settings.go`. No login: the cross-origin protection on every POST, the write-only token,
the token rule for a new URL and the relay's TV-only rule are what guard it (README, *Security*).
A save checks the box's fields, stops a play when the TV or the FileFin URL changes, writes the
file, and hands the values to the running parts (`apply` in `main.go`: the FileFin client, the
relay's allowed address, the TV, the sessions, the player). Only `listen` needs a restart.

## Routes

All one level deep, all links and redirects relative, so the page works at `/` and under any
path prefix:

`/` (home rows), `/browse?id=`, `/media?id=`, `/search?q=...`, `/poster?id=&size=`,
`POST /play` (a file, or `channel=` from Live), `POST /next`, `POST /stop`, `POST /key`,
`POST /volume`, `POST /subtitle`, `POST /audio`, `/now` (the now-playing fragment), `/remote`, `/live`,
`/youtube`, `POST /youtube`, `/api/youtube` (GET, POST and its preflight, for the browser
add-on), `/settings`, `POST /settings`, `POST /verify`, `/healthz`, `/static/`, `/s/` (the
relay).
