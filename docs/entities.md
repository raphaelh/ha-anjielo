# Entities

The integration creates one device, **Intercom**. Entity ids below assume that default name; Home
Assistant may prefix them with the area (for example `event.porch_intercom_doorbell`).

## Camera

| Entity            | Notes                                                                                                                                   |
| ----------------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| `camera.intercom` | H.264 1280×720, video only, over RTSP from the bridge (`/anjielo_video`). Home Assistant shows it with WebRTC (built-in go2rtc) or HLS. |

The stream is opened on the intercom only while someone watches; it closes a few seconds after the
last viewer leaves. There is no still image at rest: a thumbnail appears only while the stream runs.
The camera has no sound on purpose: the intercom sends sound only during a call, which turns on the
door station's microphone and ends after two minutes. The bridge's video-and-sound stream
(`/anjielo`, G.711 A-law 8 kHz) opens such a call; it reopens it before the two minutes, which leaves
a gap of about 1.5 s every 110 s. Use it from another player if you need the sound.

### Talk cameras

| Entity                                | Notes                                                                                                                             |
| ------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| `camera.intercom_talk_card_stream_hd` | Disabled by default. Push-to-talk stream (`/anjielo_talk`): video, sound and a backchannel for your voice. Used by the Talk card. |
| `camera.intercom_talk_card_stream_sd` | Disabled by default. The same with the video re-encoded in SD (640×360, about 200 kbit/s) for slow links.                         |

The bridge opens the call only while voice arrives on the backchannel and closes it 2 s after it
stops, so a player can keep the stream open and talk at any moment. See the [Talk card](cards.md#talk-card)
and its HD / SD setting.

## Events

| Entity                       | Event types                                                         | Attributes                                            |
| ---------------------------- | ------------------------------------------------------------------- | ----------------------------------------------------- |
| `event.intercom_doorbell`    | `ring`                                                              | `dp`, `raw_subtype` when the ring came as an alert    |
| `event.intercom_motion`      | `detected`                                                          | `subtype` (`motion` or `human`), `dp`, `raw_subtype`  |
| `event.intercom_alert`       | `motion`, `human`, `doorbell`, `sound`, `tamper`, `call`, `unknown` | `dp`, `raw_subtype` and the fields the intercom sends |
| `event.intercom_lock_opened` | `opened`                                                            | `source` (`lock`), `dp`                               |
| `event.intercom_gate_opened` | `opened`                                                            | `source` (`gate`), `dp`                               |

Every alert also fires `event.intercom_alert`; doorbell alerts fire `event.intercom_doorbell` and
motion or human alerts fire `event.intercom_motion` as well. The same event is not repeated within
5 seconds.

Every event also carries `event_id`: the photos of that event name the same id (the
[Activity card](cards.md#activity-card) uses it to put each photo on its event's line).

The lock and gate events mean that the intercom triggered its relay, not that the door moved: the
intercom has no position sensor. They fire for openings commanded from Home Assistant or the Smart
Life app. Openings from the monitor's own button are not reported to the bridge, and a gate remote
does not involve the intercom at all. Use a door sensor if you need the real position.

## Photos

| Entity                          | Updated                             |
| ------------------------------- | ----------------------------------- |
| `image.intercom_doorbell_photo` | after a doorbell ring               |
| `image.intercom_motion_photo`   | after motion or a person            |
| `image.intercom_alert_photo`    | after other alerts (sound, tamper…) |

When the intercom sends a picture with the event, it is used; otherwise the bridge opens the stream
and takes one, which takes **a few seconds**. The photo entity's state is the time of the photo,
so it changes when a new photo is ready. The picture is downloaded from the bridge the first time
Home Assistant asks for it.

After that first photo the bridge takes 4 more, one per second (the sharpest picture of each
second). They do not change the photo entity: they go to the event's line in the [Activity card](cards.md#activity-card),
after the first photo, and are deleted after 7 days (the first photo stays as long as the log).

## Controls

| Entity                               | Effect                                          |
| ------------------------------------ | ----------------------------------------------- |
| `button.intercom_open_lock`          | opens the door lock                             |
| `button.intercom_open_gate`          | opens the gate                                  |
| `switch.intercom_motion_detection`   | motion detection on/off                         |
| `switch.intercom_motion_zone`        | restrict motion detection to the detection zone |
| `select.intercom_motion_sensitivity` | `low`, `medium`, `high`                         |
| `select.intercom_alarm_interval`     | `0s`, `10s`, `30s`, `60s` between two alarms    |

## Diagnostics

| Entity                              | States / attributes                                                                                                                                                                            |
| ----------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `sensor.intercom_sd_card`           | `normal`, `error`, `full`, `formatting`, `no_card`                                                                                                                                             |
| `sensor.intercom_doors`             | names of the doors the monitor drives; attribute `doors`                                                                                                                                       |
| `sensor.intercom_detection_zone`    | `none`, `1 zone` or `n zones`; attributes `zones` (each with its `points`), and for the first zone `vertex_count`, `points` and `ispoly` (the intercom's polygon flag, as sent)                |
| `binary_sensor.intercom_connection` | `on` while the bridge holds the intercom's session, `off` while the intercom is unreachable (attribute `since`: when that last changed), unavailable while the bridge itself cannot be reached |

The other entities become unavailable when the bridge loses the intercom, and come back on their own
(see the [Talk card](cards.md#talk-card) for what it shows meanwhile).

## Automation examples

### Doorbell photo on your phone, with a button to open the gate

Trigger on the **photo**, not on the event: the photo is ready a few seconds after the ring, and a
notification sent on the event would carry the previous one.

```yaml
alias: Intercom - doorbell photo
mode: single
triggers:
  - trigger: state
    entity_id: image.intercom_doorbell_photo
    not_from:
      - unknown
      - unavailable
actions:
  - action: notify.mobile_app_my_phone
    data:
      title: Doorbell
      message: Someone rang at the door.
      data:
        image: /api/image_proxy/image.intercom_doorbell_photo
        actions:
          - action: INTERCOM_OPEN_GATE
            title: Open the gate
```

```yaml
alias: Intercom - open the gate from the notification
mode: single
triggers:
  - trigger: event
    event_type: mobile_app_notification_action
    event_data:
      action: INTERCOM_OPEN_GATE
actions:
  - action: button.press
    target:
      entity_id: button.intercom_open_gate
```

### Porch light when someone rings

React to the event itself when speed matters more than the photo:

```yaml
alias: Intercom - porch light on ring
mode: restart
triggers:
  - trigger: event.received
    target:
      entity_id: event.intercom_doorbell
    options:
      event_type:
        - ring
actions:
  - action: light.turn_on
    target:
      entity_id: light.porch
  - delay:
      minutes: 3
  - action: light.turn_off
    target:
      entity_id: light.porch
```
