# Setting up the TV

tvcast needs two things on the TV: **ADB debugging over the network**, and **VLC**. Nothing else
is installed, and the TV needs no internet once this is done.

## Fire TV (Fire OS)

Tested with Fire OS 8 (a TV with Fire OS built in) and VLC 3.7.

1. *Settings -> My Fire TV -> About*: select the device name with OK seven times, until it says
   you are a developer. Some Fire OS versions ask you to sign in to Amazon once for this.
2. Back to *My Fire TV -> Developer options -> ADB debugging*: **On**.
3. Install **VLC** from the app store and open it once (it asks for nothing more).

## Android TV and Google TV

From the makers' instructions; not tested with tvcast yet.

1. *Settings -> System -> About*: select "Android TV OS build" with OK seven times.
2. *Settings -> System -> Developer options -> USB debugging*: **On**, and network debugging where
   the TV offers it.
3. Install **VLC** from the app store and open it once.

TVs that only offer **wireless debugging with a pairing code** (Android 11+ style) are not
supported yet.

## Accepting tvcast's key

On tvcast's Settings page, enter the TV's address (`<ip>:5555`) and press **Verify TV**. The TV
shows "Allow USB debugging?" with the key of the machine tvcast runs on: tick **Always allow from
this computer**, choose **Allow**, and press Verify TV again. It should now say "connected, key
accepted" and "VLC is installed".

The key is `~/.android/adbkey` of the user tvcast runs as. Keep it: a new key means a new prompt
on the TV.

## On the network

- Give the TV a **fixed address** in your router, so the `tv` setting stays right.
- tvcast must be reachable from the TV at `public_url`; the TV needs nothing else. You can block
  the TV's internet in the router and keep its LAN access: playback, live TV and subtitles all
  come through tvcast.
- A TV in standby still answers ADB; tvcast sends `WAKEUP` before every play, which switches the
  screen on and does nothing to a TV that is already on.

## What tvcast leaves on the TV

- VLC's own history and settings, as with any use of VLC.
- At most one subtitle file in `/data/local/tmp/tvcast/` (a world-readable folder of adb's own
  scratch space; VLC takes a subtitle only as a file path). Stop empties it.
  To remove it entirely: `adb -s <tv> shell rm -r /data/local/tmp/tvcast`.

## When the TV does not answer

tvcast names the cause where adb's answer tells it, and shows it as a box with the steps and a
link to Settings on the page where the button was pressed (the media page, Live, the remote, the
error page); the now line shows its title and leads to the remote page. **Verify TV** on Settings
uses the same words. Standby is not a failure: a TV in standby still answers ADB.

| The page says | adb answered | What to do |
|---|---|---|
| The TV does not answer | `No route to host`, `Connection timed out`, or nothing within tvcast's time limit | Is the TV switched on (not off at the mains), on the same network, and its address in Settings still right? A fixed address in the router keeps it right. |
| ADB debugging is off on the TV | `Connection refused` | *Developer options -> ADB debugging*: **On**. A system update can switch it off and hide the developer options again: *About*, the device name, OK seven times. |
| The TV has not accepted tvcast's key | `failed to authenticate`, `device unauthorized` | Accept "Allow USB debugging?" on the TV (tick *Always allow*). No prompt? **Verify TV** drops the connection, so pressing it again makes the TV ask again. A key revoked on the TV (*Revoke USB debugging authorisations*) shows like this too. |
| The connection to the TV hangs | `device offline` | tvcast reconnects once by itself (adb's state on the tvcast machine, nothing on the TV) and tries once more; only if that fails too does the page say so. Switching the TV off and on ends it. |
| VLC is not installed on the TV | `Activity class ... does not exist` | Install VLC from the app store and open it once, or check *VLC's player* in Settings. |
| adb does not run on the tvcast machine | `executable file not found`, `no such file` | Install Android's platform tools, or give adb's full path in Settings. |

Any other answer is shown as adb's own line.

**VLC was started but never played it.** When VLC does not show the title within a minute, the
remote page and the now line say why, from what the relay saw of the stream, until the next play:

- **the TV did not fetch the stream**: `public_url` is wrong, or the TV cannot reach the tvcast
  machine (another network, a firewall);
- **the stream was asked for from another address**: the TV has a new address, so the relay
  (which serves only the TV's address) refused it; correct it in Settings;
- **VLC got the stream but did not play it**: the TV's screen shows VLC's own message.

tvcast never wakes, restarts or retries anything by itself beyond the one reconnect above.
