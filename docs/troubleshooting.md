# Troubleshooting

Start with the add-on's **Log** tab. Set `log_level: debug` (then save and restart the add-on) to
see the protocol traces and every data point the intercom reports; set it back to `info` afterwards.

For a bug report, attach the integration's diagnostics (Settings → Devices & services → Anjielo
Intercom → ⋮ → **Download diagnostics**: no token or device id inside) and the add-on log, and
mention the intercom's product id printed by the credentials tool.

A debug log (lines marked `[PROBE]` in particular) contains raw extracts of the intercom's
frames: session ids, IP addresses and network candidates. Read it before posting it publicly and
replace those values with `x`. The diagnostics file needs no editing.

## The add-on stops at once

- `Option 'device_ip' is required`: fill in the **Configuration** tab (see
  [credentials](installation.md#credentials)), save, then start the add-on.
- `incomplete configuration, missing: …`: same, for the named option.

## The entities stay unavailable

- `binary_sensor.intercom_connection` tells which side is down: `off` = the bridge runs but cannot
  reach the intercom (its attribute `since` says since when), unavailable = Home Assistant cannot
  reach the bridge (is the add-on running?).
- The add-on log should show `Intercom connected`. If it does not, check `device_ip`, that TCP 6668
  reaches the intercom (see [network](installation.md#network)) and that the local key is current (it changes
  when the intercom is paired again).
- Another local client holds the intercom's only session: stop it.

## The integration is not offered, or says the versions differ

- The add-on announces the integration to Home Assistant when it starts. Check that the
  integration is installed: in HACS, **Anjielo Intercom** must show as downloaded, not only listed
  (adding the repository does not install it). Restart Home Assistant, then look under Settings →
  Devices & services → **Discovered**.
- Still not offered: restart the add-on. If it started before the integration was installed, Home
  Assistant rejected its announcement (`Integration 'anjielo' not found` in the Home Assistant log)
  and the restart sends it again.
- `The bridge and this integration are from different releases`: update the add-on and the
  integration to the same version.

## No video

- `no answer … forward UDP from this host to it`: the intercom is behind a router that does not
  forward UDP to it, or not on the same port. See [network](installation.md#network).
- No `device_password` in the options: control works but not the video.
- The camera stays on HLS, or Home Assistant says _Stream source is not supported by go2rtc_: reload
  Home Assistant's **go2rtc** integration (Settings → Devices & services → go2rtc → ⋮ → Reload).
- The video opens but no picture comes for a while: a previous video session was not closed
  cleanly (for example after a crash) and the intercom keeps it for about 20 seconds. The bridge
  retries on its own.
- The intercom accepts the video login but never sends a picture, even after a restart of the
  add-on: unplug the monitor for a few seconds.

## The video-and-sound stream stops every two minutes

This concerns the `/anjielo` stream only (the camera entity is video only and has no limit).
The intercom ends a call after two minutes. The bridge reopens the session at `talk_rotate_s`
(110 s by default), which leaves a gap of about 1.5 s. A lower value does not help; `0` turns the
rotation off and the video then stops after two minutes.

## No photo after an event

The bridge takes the photo from the stream, which needs the video to work (see above) and
`snapshot_on_event` on. Photos arrive a few seconds after the event: in automations, trigger on the
photo entity, not on the event (see [entities](entities.md)).

## The indoor monitor shows "Busy"

The intercom is in a call: someone is talking from the Talk card, or the `/anjielo` video-and-sound
stream is open in another player. After **Stop** on the Talk card the bridge renews the video session
and the monitor is free again about a second later. Watching the video alone never makes the
monitor busy.

## The Smart Life app

The app's notifications keep working. Its live view and the bridge share the intercom's single
local session: if the app cannot show the live view while the add-on runs, stop the add-on while
you use the app.

## Known limitations

- One local session: the bridge and another local client (another bridge, tinytuya, a test script)
  cannot run at the same time.
- A call lasts 2 minutes at most (the intercom's limit); the video-and-sound stream reopens it, with
  a gap of about 1.5 s.
- The camera entity has no sound: the intercom sends sound only during a call, which also turns on
  the door station's microphone. Use the Talk card.
- Lock and gate events mean the intercom triggered its relay, not that the door moved, and openings
  from the monitor's own button are not reported.
- The intercom's model cannot be read locally: set `device_model` in the add-on if you want it shown.
- Only the `DEKCE_IDS07_KXT_M70` monitor has been tested.
