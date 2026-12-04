# Dashboard cards

The integration serves three cards and loads them in every dashboard: add them from the card picker
("Anjielo intercom", "Anjielo activity", "Anjielo detection zones") or in YAML. Their texts follow
each user's Home Assistant language (English or French), and their dates, times and numbers the
user's profile (Settings → Profile → Localization: time zone, time, date and number formats).

## Talk card

Live video with sound, a **Talk** button and the open buttons.

```yaml
type: custom:anjielo-talk-card
talk_entity: camera.intercom_talk_card_stream_hd # video, sound and microphone
open_buttons: [gate, lock] # optional: default, those not hidden on the device page
start: photo # optional: photo (default) or live
idle_timeout: 180 # optional: seconds of live video without a touch before the photo again; 0 = never
debug: false # optional: connection steps and timings under the buttons
labels: # optional: override texts
  talk: Talk
```

- **Before you start**: enable `camera.intercom_talk_card_stream_hd` (disabled by default, under
  Diagnostic on the device page), and `camera.intercom_talk_card_stream_sd` if you want SD. Open Home
  Assistant over **HTTPS**, in the companion app too: browsers give the microphone to secure pages
  only.
- **Photo first**: the card shows the latest event photo with a **Live** button, so the intercom is
  not touched when the dashboard opens. It goes live by itself when the doorbell rang less than two
  minutes ago, when it rings while the card is on screen, or when the page is opened with `?live=1`
  in its address (for the link of a doorbell notification).
- **Talk** attaches your microphone to the running video: you hear the gate and it hears you.
  **Stop** ends the call at once, and the indoor monitor is free again about a second later (the
  picture freezes for that second). Without a stop, the call ends after 2 s of silence. The intercom
  limits a call to 2 minutes.
- **Open buttons**: `button.intercom_open_gate` / `button.intercom_open_lock`, each opening on a
  second tap within 4 s. To drop one, hide it on the device page (Controls → the entity → ⚙ →
  Visible off) or choose them in the card editor.
- **HD or SD**: the intercom's HD video takes about 2 Mbit/s in daylight; away from home it leaves
  through your connection's upload, which many connections (ADSL) cannot carry. SD is the same video
  re-encoded by the bridge in 640×360, about 200 kbit/s. The card follows the integration's setting:

| Entity                                           | Notes                                                                                                                                                                             |
| ------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `select.intercom_talk_card_video_quality`        | **Talk card: video quality**: HD or SD. Kept across restarts.                                                                                                                     |
| `button.intercom_talk_card_test_upload_hd_or_sd` | **Talk card: test upload**: uploads random bytes to Cloudflare's speed test (`speed.cloudflare.com`) for a few seconds, then sets HD (3 Mbit/s or more) or SD. Only when pressed. |
| `sensor.intercom_talk_card_upload_speed`         | **Talk card: upload speed** found by the last test (diagnostic).                                                                                                                  |

- **Offline**: when the intercom is unreachable, the card says "Intercom offline since 06:58" (or
  "Anjielo Bridge unreachable") over the photo instead of trying the stream; asked to go live
  meanwhile, it makes the bridge try the intercom at once, and goes live by itself once it is back.
- **Screen locked**: while live, the card renews a short lease on the bridge as long as its video is
  painted on a visible screen. A phone locked on the dashboard paints nothing: the lease runs out and
  the bridge closes the stream instead of keeping it open all night.

## Activity card

The intercom's history: one line per ring, gate or lock opening and detection, with its photos. A
tap on a photo shows it full screen with its time; the arrows go to the newer and older photos.

```yaml
type: custom:anjielo-activity-card
kinds: [doorbell, gate, lock, motion, alert] # optional
days: 7 # optional: how far back the card goes
max_rows: 30 # optional: lines loaded at once ("Show more" for the next)
title: Activity # optional: "" for none
```

- **Default kinds**: rings and alerts; gate and lock openings when their open button is not hidden
  on the device page; motion when "Motion detection" is on. The chips at the top filter the list.
- **Grouping**: today is open, earlier days are folded. Motion events less than 20 s apart are merged
  into one line (×n). An alert that comes with a ring or a detection (within 5 s) gets no line of its
  own. In "All", detections in a row fold into one summary line, unfolded below it on a tap.
- **Openings from Home Assistant**: an opening less than 15 s after its open button was pressed in
  Home Assistant says so. Openings from the monitor or the Smart Life app are not told apart.
- **Photos**: each event's first photo, then up to 4 more, one per second (the sharpest picture of
  each second). They are saved under Media → Local media → `anjielo/pictures/<device id>/<date>/`, one
  folder per intercom (the nightly purge of one intercom never touches another's).
- **Keeping**: lines and their first photos are kept 30 days by default (integration options:
  Settings → Devices & services → Anjielo Intercom → Configure → "Keep for"), the extra photos 7 days.
  Older ones are deleted every night. The log survives restarts.

## Detection zones card

Draws the intercom's motion detection zones (1 to 4, 8 handles each) over a picture taken now from
the live stream.

```yaml
type: custom:anjielo-zone-card
entity: sensor.intercom_detection_zone # optional: first intercom by default
switch: switch.intercom_motion_zone # optional
image: image.intercom_motion_photo # optional: shown when no live picture can be taken
title: Detection zones # optional
```

- Drag the handles; **+** adds a zone (a rectangle in the middle), **Delete** removes the selected
  one (zone 1 stays), **Cancel** goes back to the saved zones. **Save** writes them and waits for the intercom's confirmation; the intercom may
  move a point by 1 %.
- Motion is filtered by zone only while **Filter motion by zone** (`switch.intercom_motion_zone`) is
  on.
- Opening the stream for the picture also makes the intercom send its current zones; **Refresh**
  reads them again.

### The `anjielo.set_detection_zones` action

The card uses it; automations and scripts can too:

```yaml
action: anjielo.set_detection_zones
data:
  zones:
    - points: [10, 10, 50, 10, 90, 10, 90, 50, 90, 90, 50, 90, 10, 90, 10, 50]
  entity_id: switch.intercom_motion_zone # optional: any entity of the intercom
response_variable: kept # the zones as the intercom kept them
```

Each zone has 8 vertices (`x1, y1, …, x8, y8`), whole numbers from 0 to 100: percent of the picture
from its top-left corner. 1 to 4 zones; invalid zones are refused before anything is sent.
