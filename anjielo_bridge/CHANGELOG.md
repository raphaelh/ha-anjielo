# Changelog

## 0.1.0

First release of the add-on and the integration, together:

- Local control of the Anjielo video intercom over its single local session (no cloud per
  session): doorbell, motion, alert, lock and gate events; open buttons; motion settings; SD card,
  doors and connection diagnostics.
- Photos of each event (the intercom's own, or taken from the stream), then up to 4 more, one per
  second; kept in Home Assistant's media with the Activity log.
- Live video (H.264 720p) opened only while someone watches; a video-and-sound stream and a
  push-to-talk stream with a backchannel, in HD or SD (re-encoded for slow links).
- Dashboard cards: Talk (live video, sound, microphone, open buttons), Activity (history with
  photos), Detection zones (1 to 4 zones over a live picture) and the
  `anjielo.set_detection_zones` action.
- Automatic setup: the add-on announces the integration; NAT between Home Assistant and the
  intercom detected on its own.
- The API and RTSP are reachable only from Home Assistant's machine unless `expose_on_network` is
  on, always with the token (five wrong tokens in a row block an address for a minute); AppArmor
  profile.
- Interface in English and French, following each user's language, time zone, time, date and number
  formats.
