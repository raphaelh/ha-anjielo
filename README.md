# Anjielo Intercom for Home Assistant

Local control of the **Anjielo video intercom** (a Tuya monitor) from Home Assistant, with no cloud
round trip per session: events, photos, live video with sound, talking to the gate, opening it,
settings and detection zones.

It has two parts, released together with the same version:

- **Anjielo Bridge**, a Home Assistant add-on (app). It keeps the intercom's only local session open
  and serves an HTTP API and RTSP streams to Home Assistant.
- **Anjielo Intercom**, an integration (HACS), with three dashboard cards. The add-on sets it up
  automatically.

```mermaid
flowchart LR
  I[Intercom monitor] -- "TCP 6668 control<br/>UDP video and sound" --- B[Anjielo Bridge add-on]
  B -- "HTTP API, events, photos<br/>RTSP streams" --- H[Anjielo Intercom integration]
  H --- C[Dashboard cards:<br/>Talk, Activity, Detection zones]
  H --- A[Automations, notifications]
```

## What you get

One "Intercom" device with:

- **Events**: doorbell, motion, alert, lock opened, gate opened (pushed live, no polling);
- **Photos** of each ring, detection and opening, kept in Home Assistant's media for 30 days;
- **Buttons**: open the lock, open the gate;
- **Settings**: motion detection, sensitivity, alarm interval, detection zones (1 to 4);
- **Camera**: H.264 720p, opened only while someone watches;
- **Diagnostics**: connection, SD card, doors, detection zones.

And three cards, loaded automatically ([cards](docs/cards.md)):

- **Talk**: live video with sound, a Talk button (your phone's microphone to the gate) and the open
  buttons, in HD or SD for slow links;
- **Activity**: the history of rings, openings and detections with their photos;
- **Detection zones**: draw the motion detection zones over a live picture.

The interface is in English and French, and follows each user's Home Assistant language, time zone,
time, date and number formats.

## Requirements

- An Anjielo intercom monitor already set up in the Smart Life app. Only the
  `DEKCE_IDS07_KXT_M70` monitor has been tested; other Tuya intercoms may work partially.
- Home Assistant 2026.10 or later, OS or Supervised, on **aarch64** or **amd64** (for the add-on).
- The intercom reachable from Home Assistant on TCP 6668 and UDP.
- Three values from your own Smart Life account: device id, local key and device password.
- For Talk: Home Assistant opened over HTTPS (browsers give the microphone to secure pages only).

## Installation

1. **Credentials.** On any computer with [uv](https://docs.astral.sh/uv/):

   ```bash
   uv run https://github.com/raphaelh/ha-anjielo/releases/latest/download/get_credentials.py
   ```

   It asks for your Smart Life email, country code and password (never stored), lists your
   devices and prints `device_id`, `local_key` and `device_password` for the intercom.

2. **Add-on.** Settings → Apps → App store → ⋮ → Repositories → add
   `https://github.com/raphaelh/ha-anjielo`, then install **Anjielo Bridge**. In its
   **Configuration** tab set `device_ip` and the three values, then start it.
3. **Integration.** In HACS, ⋮ → Custom repositories → add
   `https://github.com/raphaelh/ha-anjielo`, type Integration. Then open **Anjielo Intercom** in
   HACS and download it: adding the repository alone does not install it. Restart Home Assistant.
4. Settings → Devices & services: confirm the discovered **Anjielo Intercom**. Not there? Restart
   the add-on: it announces the integration again (see
   [troubleshooting](docs/troubleshooting.md#the-integration-is-not-offered-or-says-the-versions-differ)).

If the intercom sits behind another router, see [installation](docs/installation.md#intercom-behind-another-router).

## Documentation

- [Installation](docs/installation.md): credentials, network (same network or behind another
  router), ports, the single local session.
- [Entities](docs/entities.md): every entity, its states, photos and automation examples.
- [Cards](docs/cards.md): Talk, Activity and Detection zones cards, the zones action.
- [Troubleshooting](docs/troubleshooting.md), including known limitations.

## Removal

1. Settings → Devices & services → Anjielo Intercom → ⋮ → Delete.
2. Remove **Anjielo Intercom** from HACS, then restart Home Assistant.
3. Stop and uninstall the **Anjielo Bridge** add-on (its API token and last photos go with it).
4. The photos kept for the Activity card stay in Media → Local media → `anjielo`: delete the folder if
   you do not want them.

## Disclaimer

Independent community project, **not affiliated with or endorsed by Anjielo or Tuya**. Their names
are trademarks of their respective owners, used only to describe the supported device. Use it with
your own device and account.

## Credits

- [tuya-lan](https://github.com/luukvisser/tuya-lan) (MIT), the local Tuya protocol library the
  bridge is built on, vendored with changes in `bridge/tuya-lan` (see its `CHANGES.md`).
- [tuya-ipc-p2p-sdk](https://github.com/roquerodrigo/tuya-ipc-p2p-sdk) (MIT), used by the
  credentials tool.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately: [SECURITY.md](SECURITY.md).

## License

MIT, see [LICENSE](LICENSE).
