# Installation

Details behind the four steps of the [README](../README.md#installation).

## Credentials

The bridge works on your local network only, but it needs three values that are stored in your
Smart Life (Tuya) account:

| Value             | Used for                                      | Changes when                 |
| ----------------- | --------------------------------------------- | ---------------------------- |
| `device_id`       | identifies the intercom                       | never                        |
| `local_key`       | encrypts the local control session (TCP 6668) | the intercom is paired again |
| `device_password` | logs in to the local video session            | does not change in practice  |

### With the credentials tool (recommended)

`tools/get_credentials.py` logs in to **your own** account with the public
[tuya-ipc-p2p-sdk](https://github.com/roquerodrigo/tuya-ipc-p2p-sdk) library (the API the
Smart Life app uses), lists your devices and prints the three values for the one you pick.

With [uv](https://docs.astral.sh/uv/) on any computer (it installs the dependency in a
throw-away environment):

```bash
uv run https://github.com/raphaelh/ha-anjielo/releases/latest/download/get_credentials.py
```

(Each release also lists the file's SHA-256 in `SHA256SUMS`.)

or from a clone of this repository:

```bash
uv run tools/get_credentials.py        # or: pipx run tools/get_credentials.py
```

or with plain Python 3.12+:

```bash
pip install tuya-ipc-p2p-sdk==0.1.3
python3 tools/get_credentials.py
```

It asks for:

- the **email** of your Smart Life account;
- the **phone country code** of the account (33 for France, 49 for Germany, 1 for the USA…);
- the **region** of the account's data center: `eu` (Europe, the default), `we` (western Europe,
  for some accounts), `us` (Americas), `cn` (China), `in` (India). If the login is refused,
  try the other European one;
- your **password**, typed without echo.

Nothing is stored. Options: `--device-id` skips the device list, `--output FILE` also writes the
three values to a JSON file readable by you only (mode 0600).

Paste the values into the add-on's **Configuration** tab. They are secrets: anyone on your network
who has them can control the intercom and watch its camera.

### After pairing the intercom again

Removing the intercom from the app and adding it again gives it a **new local key**. The bridge
then logs a connection error: run the tool again and update the add-on options with all three
values it prints.

### Other ways

- **Local key only:** the [tinytuya](https://github.com/jasonacox/tinytuya) wizard with a free
  Tuya IoT developer account, linked to your Smart Life account, also lists the local keys. It does
  not give the device password.
- **Device password:** the tool above is the only documented way.

## Network

The bridge talks to the intercom on your local network only:

- **TCP 6668** to the intercom: control, events and the signalling of the video;
- **UDP**, a random port the intercom picks for each video session: the video and the sound.

There is no RTSP or ONVIF on the intercom itself; the bridge provides them.

### Same network (simple case)

Home Assistant and the intercom are on the same LAN:

- set `device_ip` to the intercom's address. Give the intercom a fixed address (a DHCP
  reservation in your router) so it does not change;
- nothing else to do.

### Intercom behind another router

A common setup: the intercom is on a second router's Wi-Fi (for example a mesh or travel
router on `10.0.1.0/24`) while Home Assistant is upstream (`10.0.0.0/24`), and the upstream
network has no route to the second LAN. Home Assistant cannot reach the intercom directly.

On the **second router**, forward to the intercom, from Home Assistant's address only:

| Protocol | Port      | To                  |
| -------- | --------- | ------------------- |
| TCP      | 6668      | intercom, port 6668 |
| UDP      | all ports | intercom, same port |

Then set `device_ip` to the **second router's address on Home Assistant's side** (its WAN
address, for example `10.0.0.2`).

The bridge detects the NAT on its own: the intercom announces its own LAN address for the video,
which Home Assistant cannot reach, so the bridge also tries the router's address on the same port
and keeps the one that answers. The add-on log then says once:

```text
Intercom reached through NAT: media via the router's port forward announced=10.0.1.20:40000 used=10.0.0.2:40000
```

The first video session after the add-on starts takes about one second longer for that check.
Turning on the `peer_from_session` option skips it.

If the video never starts and the log ends with `no answer … forward UDP from this host to it`,
the UDP forward is missing or does not keep the port.

#### Example: OpenWrt

On the second router, with Home Assistant at `10.0.0.4` and the intercom at `10.0.1.20`:

```sh
uci add firewall redirect
uci set firewall.@redirect[-1].name='intercom-tcp'
uci set firewall.@redirect[-1].src='wan'
uci set firewall.@redirect[-1].src_ip='10.0.0.4'
uci set firewall.@redirect[-1].src_dport='6668'
uci set firewall.@redirect[-1].dest='lan'
uci set firewall.@redirect[-1].dest_ip='10.0.1.20'
uci set firewall.@redirect[-1].dest_port='6668'
uci set firewall.@redirect[-1].proto='tcp'
uci set firewall.@redirect[-1].target='DNAT'

uci add firewall redirect
uci set firewall.@redirect[-1].name='intercom-udp'
uci set firewall.@redirect[-1].src='wan'
uci set firewall.@redirect[-1].src_ip='10.0.0.4'
uci set firewall.@redirect[-1].dest='lan'
uci set firewall.@redirect[-1].dest_ip='10.0.1.20'
uci set firewall.@redirect[-1].proto='udp'
uci set firewall.@redirect[-1].target='DNAT'

uci commit firewall && /etc/init.d/firewall reload
```

Limiting both rules to Home Assistant's address (`src_ip`) keeps the intercom closed to the
rest of the upstream network.

## Ports of the bridge

The add-on runs on the host network. By default it listens only on the Supervisor's internal network
(the host's `hassio` interface), which Home Assistant, its go2rtc and the Supervisor's watchdog
reach, but the rest of your network does not. The other add-ons of the machine can reach it too: like
everyone, they need the API token, which only the add-on and the integration hold, and five wrong
tokens in a row block an address for a minute. Turn on `expose_on_network` to reach the streams from
another device (another player, a bridge used without the integration).

| Port     | Use                                                                                                                         | Protection                           |
| -------- | --------------------------------------------------------------------------------------------------------------------------- | ------------------------------------ |
| TCP 8565 | HTTP API for the integration                                                                                                | API token                            |
| TCP 8564 | RTSP: `/anjielo` video and sound, `/anjielo_video` video only, `/anjielo_talk` and `/anjielo_talk_sd` push-to-talk (HD, SD) | user `anjielo`, password = API token |

The token is generated on the add-on's first start and handed to the integration
automatically. `GET /api/health` answers without a token (watchdog).

## One local session

The intercom accepts **one** local session at a time, and the bridge keeps it open. Do not run
another local client against the intercom at the same time (another bridge, a test script,
tinytuya…): one of them would be disconnected.

The Smart Life app's notifications keep working. Its live view and the bridge share that single
session: if the app cannot show the live view while the add-on runs, stop the add-on while you use
the app.
