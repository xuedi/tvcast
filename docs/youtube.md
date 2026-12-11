# YouTube

tvcast plays YouTube videos on the TV too, and the TV still needs no internet: tvcast asks
[yt-dlp](https://github.com/yt-dlp/yt-dlp) where a video's stream is and passes the stream on,
the way it passes a live channel. It keeps nothing: no list, no history, no copies. YouTube is
**off until a yt-dlp program is set** on Settings.

Two ways in:

- **The YouTube page** (the **YouTube** link next to *Live*): paste a link, **Play on TV**. From
  a phone: "Share → Copy link" in the YouTube app, then paste.
- **The browser add-on** [tvcast-firefox](https://github.com/xuedi/tvcast-firefox): a TV button
  in the corner of YouTube's player, and "Play on TV" on any YouTube link. It sends the video
  from where you were watching.

Links tvcast reads: `youtube.com/watch?v=…`, `youtu.be/…`, `/shorts/…`, `/live/…`, `/embed/…`,
the mobile and music sites, or a bare video id. A `t=` (`90`, `90s`, `1m30s`) starts there; a
playlist link plays its video.

## Installing yt-dlp

yt-dlp is not part of tvcast. Install it on the machine tvcast runs on, with
[Deno](https://deno.com): yt-dlp needs a JavaScript runtime for YouTube since 2025.11, and Deno is
the one it uses by default.

- **The release binaries** need no root and update themselves: `yt-dlp_linux` (amd64) or
  `yt-dlp_linux_aarch64` (arm64) from yt-dlp's
  [releases](https://github.com/yt-dlp/yt-dlp/releases), Deno from its
  [releases](https://github.com/denoland/deno/releases), both into `~/.local/bin`, and the yt-dlp
  program on Settings as its full path. tvcast puts that folder first on the `PATH` it runs
  yt-dlp with, so yt-dlp finds Deno next to it even when the service's `PATH` lacks
  `~/.local/bin`. Then `yt-dlp -U` and `deno upgrade` keep them current.
- **Or your distribution's packages** (Arch: `yt-dlp` and `deno`), if they are recent: an old
  yt-dlp fails on YouTube sooner or later.

**Keep yt-dlp up to date.** YouTube changes every few months, and an old yt-dlp then fails with
"Sign in to confirm you're not a bot" or a 403. Updating fixes it nearly always.

On Settings, **YouTube**: the yt-dlp program (`yt-dlp` from the `PATH`, or a full path; empty is
off) and the **highest quality** (1080p, 720p or 480p). **Verify YouTube** runs it and finds the
stream of a test video (Big Buck Bunny, the Blender Foundation's open film).

## What plays

YouTube hands yt-dlp an **HLS master playlist**: variants of the picture from 144p to 4K, each
naming an audio track. VLC plays a variant and its audio together, so nothing is merged or
converted on tvcast's machine. tvcast cuts the playlist to the **H.264 variants up to the highest
quality** set: every TV decodes H.264 in hardware, and VLC would otherwise climb to 4K VP9 and
first read every variant's playlist. VLC picks among the rest by the network, as it does for live
channels. Of the **audio tracks** only the original language stays: YouTube lists auto-dubbed
tracks next to it, none marked as the default, so VLC might play a dub; with dozens of dubs the
playlist grows too long for VLC to recognise it at all. Without an HLS playlist (rare), tvcast takes the best plain stream with sound and
picture in one file, which YouTube offers at 360p.

While a video plays, Now playing shows its title and position; pause, seeking, volume and Stop
work. Nothing is reported to FileFin, and there is no next episode. A YouTube live stream plays
like a live channel (no pause, no seeking).

**What does not play**: private, members-only and age-restricted videos (they need a sign-in,
which tvcast does not do), live streams that have not started, and anything not on YouTube.

**Stream addresses expire** about 6 hours after tvcast asked for them: a video paused overnight
does not go on. Send it again.

## For the add-on: /api/youtube

`POST /api/youtube` with JSON `{"url": "<link>", "t": <seconds>}` (or a form with `url` and `t`)
plays the video, from `t` when given, else from the link's own `t=`. It answers
`{"ok": true, "title": "…"}` or `{"ok": false, "error": "…"}` in words for the user, with 400 for
a link that is not YouTube, 404 while YouTube is off, 502 when yt-dlp or the TV fails.
`GET /api/youtube` answers `{"ok": true, "version": "…", "youtube": true|false}`.

This is the one route that takes requests from another origin, and only from a **browser add-on**
(`Origin: moz-extension://…` or `chrome-extension://…`), which no web page can send: tvcast answers
their CORS preflight and nobody else's, so no website, YouTube's own scripts included, can start a
play. Requests without an `Origin` (curl, scripts) and from tvcast's own page are taken as well.

```bash
curl -d url=https://youtu.be/aqz-KE-bpKQ -d t=1m http://<tvcast>:8096/api/youtube
```

## How the relay passes it

A YouTube play gets a ticket like a live channel's (see [live-channels.md](live-channels.md):
the upstream mirrored under the ticket, absolute addresses in playlists rewritten, redirects
passed to VLC), with four differences:

- **Only YouTube's hosts** pass (`googlevideo.com`, `youtube.com`, https only), whatever a
  playlist or a redirect names, and never a local address.
- **The master playlist is cut** to the H.264 variants up to the highest quality, and each
  audio group to one track, the original language (else the default, else the first), marked
  `DEFAULT=YES`.
- **A recording is passed whole**, not trimmed like a live window; its length (the sum of the
  media playlist's `#EXTINF`) goes to the session.
- **Timestamps are moved 10 s later.** YouTube's segments start at 0 (the first frame's DTS is
  0, and there is no PCR), and VLC on Android derives its clock a little before that, below
  zero, where it aborts: every video played from its first seconds closed within moments. The
  relay adds 10 s, in place, to the PTS and DTS of each PES header and to the PCR of the video
  segments (MPEG-TS), and to the ID3 `transportStreamTimestamp` at the start of each audio
  segment (packed AAC). Nothing else changes, not a byte's position, so lengths, ranges and
  seeking stay as they are. Apple's own segmenter starts streams at 10 s for the same reason.

yt-dlp is only ever asked about `https://www.youtube.com/watch?v=<id>`, built from the 11-character
id read out of the link, so no other site and no other argument reaches it.
