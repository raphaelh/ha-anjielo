# Anjielo Bridge

Local bridge for the Anjielo video intercom (a Tuya device). It keeps the intercom's only local
session open and gives Home Assistant, without any cloud round trip per session, the events and
their photos, the open buttons, the settings, the live video with sound and talking to the gate.

Once the add-on runs, Home Assistant offers the **Anjielo Intercom** integration in
**Settings > Devices & services**: confirm it, nothing else to type.

## Before you start

- You need three values from your own Smart Life account: the **device id**, the **local key** and
  the **device password** ([installation: credentials](https://github.com/raphaelh/ha-anjielo/blob/main/docs/installation.md#credentials)).
- The intercom accepts **one** local session at a time: stop any other local client (another bridge,
  a test script) before starting the add-on.

## Options

| Option              | Description                                                                                                                                                                                |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `device_ip`         | Address of the intercom as seen from Home Assistant.                                                                                                                                       |
| `device_id`         | The intercom's Tuya device id.                                                                                                                                                             |
| `local_key`         | The intercom's Tuya local key. It changes when the intercom is paired again.                                                                                                               |
| `device_password`   | The media password. Without it, control works but video, sound and photos do not.                                                                                                          |
| `device_model`      | Optional: the model shown on the device page (cannot be read locally).                                                                                                                     |
| `protocol_version`  | Tuya protocol version: `3.4` (default, spoken by the tested DEKCE_IDS07_KXT_M70) or `3.3`, spoken by the Anjielo Smart 86121 and its clones. A configured `3.3` is the only version tried. |
| `unlock_dp`         | Data point written by the open lock button: `235` (default, the tested DEKCE_IDS07_KXT_M70) or `148`, the "Accessory lock" relay of the Anjielo Smart 86121 and its clones.                |
| `unlock_media`      | The Anjielo Smart 86121 ignores the unlock data point unless a media session is open: on, the bridge holds one for the unlock pulse (about 3 s).                                           |
| `peer_from_session` | Intercom behind another router: detected automatically; turning it on only skips the detection (see below).                                                                                |
| `audio_gain_db`     | Gain applied to the intercom's microphone, in dB (default 24, 0 = unchanged).                                                                                                              |
| `talk_rotate_s`     | Video-and-sound stream only: the intercom ends a call after 2 minutes; the bridge reopens it before that (default 110 s, 0 = never).                                                       |
| `snapshot_on_event` | Take a photo on doorbell, motion and alert events (default on).                                                                                                                            |
| `expose_on_network` | Off (default): the RTSP stream and the API are reachable only from this machine (Home Assistant and the other add-ons). On: from the local network too. The API token is always required.  |
| `log_level`         | `debug` shows protocol traces and every data point the intercom reports.                                                                                                                   |

## Network

- **Same network** as Home Assistant: set `device_ip` to the intercom's address.
- **Behind another router**: forward TCP 6668 and UDP from Home Assistant's address to the intercom,
  and set `device_ip` to the router's address. The bridge detects the NAT on its own (the log says
  "Intercom reached through NAT"). Details: [installation: network](https://github.com/raphaelh/ha-anjielo/blob/main/docs/installation.md#network).
- The RTSP stream (TCP 8564) and the HTTP API (TCP 8565) are reachable only from this machine (Home
  Assistant and the other add-ons) unless `expose_on_network` is on. Both require the API token,
  generated on first start and kept in the add-on's data; five wrong tokens in a row block an address
  for a minute.

More: [entities](https://github.com/raphaelh/ha-anjielo/blob/main/docs/entities.md), [cards](https://github.com/raphaelh/ha-anjielo/blob/main/docs/cards.md), [troubleshooting](https://github.com/raphaelh/ha-anjielo/blob/main/docs/troubleshooting.md).

## Disclaimer

Independent community project, **not affiliated with or endorsed by Anjielo or Tuya**. The icon is
original artwork.
