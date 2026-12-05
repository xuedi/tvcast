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

The page says "the TV does not answer ADB". The usual reasons: the TV is fully off or asleep
deeply, ADB debugging was switched off (a system update can do that), the key was revoked
(*Developer options -> Revoke USB debugging authorisations*), or the TV has a new address.
**Verify TV** on Settings tells which step fails.
