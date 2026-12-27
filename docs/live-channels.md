# Live channels

A live channel is a **title and a stream URL**, kept in the config (`channels`). The **Live**
page shows one button per channel; pressing it plays the channel on the TV through tvcast, so the
TV still needs no internet. tvcast keeps no programme guide, no logos and no recordings.

## Adding channels

On Settings, **Live channels**: one row per channel (title, stream URL, Verify, up, down, remove)
and an empty row to add one. Every button saves the whole box; empty rows are dropped.

**Verify** fetches the URL the way the relay would and says what it found: "HLS, 5 qualities",
"HLS, one quality", "a plain stream (video/mp4)", "a recording (it ends)", or why not.

A stream URL is the HLS address the broadcaster's own web player uses (it usually ends in
`.m3u8`), or a plain video stream. Streams behind a login, cookies, expiring tokens or DRM do not
play; tvcast does not work around them. Broadcasters move their streams now and then: Verify says
when one stops answering.

## Presets

A **preset** is a button that adds a list of channels in one go: only the ones whose URL is not
in the list yet, so a renamed channel stays as it is. tvcast ships one, **German public TV** (Das
Erste, ZDF, ZDFneo, ZDFinfo, 3sat, phoenix, arte, tagesschau24 and the regional BR, HR, MDR, NDR,
RBB, WDR). Most of them answer only from Germany. More presets are welcome: they live in
`internal/config/presets.go`.

## While a channel plays

Now playing shows the title and **Live** instead of a position. Live TV has **no pause and no
seeking**: Stop, and start the channel again from Live. Volume, Stop and TV on work as always.
Nothing is reported to FileFin.

**Audio.** Many broadcasters send several audio tracks: the normal sound, clear speech, an audio
description, the original language. A channel always starts with its normal sound. The remote page
has an **Audio** select with the channel's tracks, by the broadcaster's names; it is not there for a
channel with one sound. Switching starts the channel again, a few seconds without a picture, and is
refused in the first 10 seconds after a start. The choice holds until the channel is stopped or
another one starts.

## How the relay plays it

A live ticket is bound to the channel's URL. VLC plays the upstream **mirrored** under the ticket:

```
/s/<ticket>/u/<scheme>/<host>/<path>?<query>  ->  <scheme>://<host>/<path>?<query>
```

so a playlist's relative names resolve under the ticket by themselves. What a playlist names by
an absolute URL, a scheme-relative URL or a root path (variants, audio and subtitle lists) is
rewritten into that form as the playlist streams through, line by line. Redirects go to VLC,
rewritten the same way.

**Trimming.** Broadcasters list two to three hours of two-second segments, and VLC on a TV needs
a millisecond or more per playlist line before the first picture (37 s for a 5400-line playlist).
So a live media playlist reaches the TV cut to its newest segments covering **5 minutes**, with the
sequence numbers and the last key or map carried over. The first picture then comes in 2-6 s.

**One audio track.** Given several, VLC may play any of them, the audio description too. So the
master playlist reaches it with one track per audio group: the one chosen on the remote page, else
the first default that is no audio description, else the first that is none. A switch is a new
ticket for the other track.

**What may pass.** The relay must not become the TV's way out to anywhere:

- only the hosts the channel URL, its playlists and its redirects named; anything else is 403;
- no loopback, private, link-local, CGNAT or multicast address (checked on the address actually
  dialled), unless the channel's own host is on your LAN;
- only the TV and loopback as clients; no proxy from the environment, no cookies,
  `User-Agent: tvcast`.
