# Configuration

tvcast reads one file, `~/.config/tvcast/config.json` (`$XDG_CONFIG_HOME/tvcast/config.json`, or
the path given with `-config`). It holds the FileFin token, so it must be readable by its owner
only: tvcast refuses to start when it is not mode 0600 (or stricter).

Everything in it is edited on the **Settings** page, which writes the file back (a temp file,
synced and renamed over the old one, 0600) and applies the new values at once, without a restart.
Editing the file by hand works too; tvcast reads it at start.

## Starting without a file

| The file | tvcast |
|---|---|
| missing | starts with the defaults below and shows **only Settings** until the first save |
| missing the address for the TV, the TV, the FileFin URL or token | starts and shows only Settings |
| bad JSON, an unknown key, a value that does not parse, readable by others | **refuses to start**, with the reason, so a typo is never overwritten by an empty form |

While tvcast is not set up, every page leads to Settings, `/s/` answers 503, and `/healthz` and
the stylesheet keep working. The address for the TV is prefilled from the address your browser
used. **Save and start** completes the setup.

## Keys

```json
{
  "listen": ":8096",
  "public_url": "http://192.168.1.10:8096",
  "tv": "192.168.1.20:5555",
  "adb": "adb",
  "vlc_component": "org.videolan.vlc/.gui.video.VideoPlayerActivity",
  "dry_run": false,
  "sources": [
    { "name": "FileFin", "url": "https://filefin.example.org", "token": "ffpat_..." }
  ],
  "channels": [
    { "title": "Das Erste", "url": "https://daserste-live.ard-mcdn.de/daserste/live/hls/de/master.m3u8" }
  ],
  "ytdlp": "yt-dlp",
  "youtube_max": 720
}
```

| Key | Default | Meaning |
|---|---|---|
| `listen` | `:8096` | Where the page and the relay listen. Every address by default, so a box without a screen can be set up from another machine. Not on the Settings page (a wrong value would lock it out); a change needs a restart. |
| `public_url` | (needed) | How the **TV** reaches this tvcast: `http://<this box's LAN address>:<port>`, no path. VLC plays from here. |
| `tv` | (needed) | The TV's ADB address, `host:port`, usually port `5555`. Give the TV a fixed address in your router. |
| `adb` | `adb` | The adb program: `adb` from the `PATH`, or a full path. |
| `vlc_component` | VLC's video player | The activity tvcast starts on the TV, `package/activity`. Keep it unless a VLC update changes it. |
| `dry_run` | `false` | Log the ADB commands and the reports to FileFin instead of sending them. The page works; the TV and FileFin are left alone. |
| `sources` | (needed) | FileFin servers: `name`, `url`, `token` (a personal access token). Only the first is used so far; further ones are kept as they are. |
| `channels` | none | Live channels: `title` and `url` each, in the order of the Live page. See [live-channels.md](live-channels.md). |
| `ytdlp` | none (YouTube off) | The yt-dlp program that finds YouTube videos' streams: `yt-dlp` from the `PATH`, or a full path. See [youtube.md](youtube.md). |
| `youtube_max` | `1080` | The highest YouTube quality, `1080`, `720` or `480` (the shorter side of the picture). |
| `keep_cue_times` | `false` | `true` passes subtitles with the cue times of the file. By default short cues get more time to read, as far as the next cue allows ([architecture.md](architecture.md#subtitles)). |

## The Settings page

Boxes for **TV**, **FileFin**, **Live channels**, **YouTube**, and a read-only **Server** box (listen address,
config path, version). Each box is its own form and saves only its fields. Every field has a help
line; the TV box has a foldable **How to switch ADB on** ([tv-setup.md](tv-setup.md)).

- **Verify** tries the values in the form, saved or not: FileFin (`GET /api/categories` with the
  URL and token), the address for the TV (tvcast's own `/healthz` there), adb (`adb version`),
  the TV (`adb connect`, `get-state`), VLC (`pm path`), each live channel, and YouTube (yt-dlp's
  version, and a test video's stream found).
- **Status** at the top runs the same checks on the saved settings each time the page opens.
- **The token** is never sent to a browser. Its field stays empty ("leave empty to keep it").
  A new FileFin URL needs the token typed again, so the stored token never goes to another
  server.
- Changing the TV address or the FileFin URL while something plays asks first, then stops the
  play.

## Logs

tvcast logs to stderr, so with the user unit to the journal: `journalctl --user -u tvcast`.
Every action on the TV is logged with the command and the TV's answer; `-debug` adds every relay
request and every progress checkpoint.
