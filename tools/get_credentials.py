#!/usr/bin/env python3
# /// script
# requires-python = ">=3.12"
# dependencies = ["tuya-ipc-p2p-sdk==0.1.3"]
# ///
"""Print the credentials the Anjielo Bridge add-on needs, from your own Smart Life account.

The bridge talks to the intercom on your local network only, but it needs three
values that live in your Smart Life (Tuya) account:

  device_id        the intercom's id
  local_key        the key of the local control protocol
  device_password  the password of the local video session

This tool logs in to YOUR account with the public `tuya-ipc-p2p-sdk` library
(the same API the Smart Life app uses), lists your devices and prints the three
values for the one you pick. Your Smart Life email and password are asked for
at run time and never written anywhere.

Run it with uv (installs the dependency in a throw-away environment):

    uv run tools/get_credentials.py

or with pipx:

    pipx run tools/get_credentials.py

Notes:
- The local_key changes when the intercom is paired again (removed and added in
  the app): run this tool again after that. The device_password does not change.
- The values are secrets: anyone on your network who has them can control the
  intercom and watch its camera. Paste them into the add-on options and do not
  share them.
- The intercom's IP address is not in the account: look it up in your router.
"""

from __future__ import annotations

import argparse
import asyncio
import getpass
import json
import os
import stat
import sys
from pathlib import Path

try:
    from tuya_ipc_p2p_sdk import (
        REGIONS,
        TuyaDevice,
        TuyaIpcP2pAuthenticationError,
        TuyaIpcP2pClient,
        TuyaIpcP2pError,
    )
except ImportError:  # pragma: no cover - depends on how the tool is started
    sys.exit(
        "Missing dependency: run this tool with `uv run tools/get_credentials.py`\n"
        "or install it first: pip install tuya-ipc-p2p-sdk==0.1.3"
    )

DEFAULT_REGION = "eu"


def ask(prompt: str, default: str = "") -> str:
    suffix = f" [{default}]" if default else ""
    value = input(f"{prompt}{suffix}: ").strip()
    return value or default


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Print device_id, local_key and device_password of a Tuya intercom "
        "from your own Smart Life account."
    )
    parser.add_argument("--email", help="Smart Life account email (asked if omitted)")
    parser.add_argument(
        "--country-code",
        help="phone country code of the account, e.g. 33 for France, 1 for the USA (asked if omitted)",
    )
    parser.add_argument(
        "--region",
        choices=REGIONS,
        help=f"data center of the account (default {DEFAULT_REGION}; us for the Americas, "
        "cn for China, in for India)",
    )
    parser.add_argument("--device-id", help="skip the device list and use this device id")
    parser.add_argument(
        "--output",
        type=Path,
        help="also write the values to this JSON file (created with mode 0600)",
    )
    return parser.parse_args(argv)


def pick_device(devices: list[TuyaDevice], device_id: str | None) -> TuyaDevice:
    if device_id:
        for device in devices:
            if device.device_id == device_id:
                return device
        sys.exit(f"No device with id {device_id} on this account.")
    if not devices:
        sys.exit("This account has no devices.")
    print("\nDevices on this account:")
    for index, device in enumerate(devices, start=1):
        state = "online" if device.online else "offline"
        print(f"  {index:2}. {device.name}  ({device.category}, {state}, id {device.device_id})")
    while True:
        choice = ask("\nNumber of the intercom")
        if choice.isdigit() and 1 <= int(choice) <= len(devices):
            return devices[int(choice) - 1]
        print(f"Type a number between 1 and {len(devices)}.")


def write_output(path: Path, values: dict[str, str]) -> None:
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC
    fd = os.open(path, flags, stat.S_IRUSR | stat.S_IWUSR)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(values, handle, indent=2)
        handle.write("\n")
    path.chmod(stat.S_IRUSR | stat.S_IWUSR)


async def run(args: argparse.Namespace) -> int:
    email = args.email or ask("Smart Life email")
    country_code = args.country_code or ask("Phone country code of the account (e.g. 33)")
    region = args.region or ask(f"Region ({'/'.join(REGIONS)})", DEFAULT_REGION)
    if region not in REGIONS:
        sys.exit(f"Unknown region {region!r}: use one of {', '.join(REGIONS)}.")
    password = getpass.getpass("Smart Life password (not shown): ")
    if not (email and country_code and password):
        sys.exit("Email, country code and password are all needed.")

    async with TuyaIpcP2pClient(email, password, country_code, region) as client:
        try:
            await client.async_login()
        except TuyaIpcP2pAuthenticationError:
            sys.exit(
                "Login refused: check the email, the password, the country code and the "
                "region (an account created in Europe uses region eu)."
            )
        device = pick_device(await client.async_list_devices(), args.device_id)
        if not device.local_key:
            sys.exit(f"The account does not give a local key for {device.name}.")
        config = await client.async_stream_config(device.device_id, device.local_key)
        if not config.device_password:
            sys.exit(f"{device.name} has no video password in the account: is it a camera or an intercom?")

    values = {
        "device_id": device.device_id,
        "local_key": device.local_key,
        "device_password": config.device_password,
    }
    print(f"\nAnjielo Bridge add-on options for {device.name}:\n")
    for key, value in values.items():
        print(f"  {key}: {value}")
    if device.product_id:
        print(f"\n(product id {device.product_id}: mention it when you report an issue)")
    print("\nThese are secrets: paste them into the add-on options, do not share them.")
    if args.output:
        write_output(args.output, values)
        print(f"Also written to {args.output} (mode 0600).")
    return 0


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        return asyncio.run(run(args))
    except KeyboardInterrupt:
        return 130
    except TuyaIpcP2pError as err:
        print(f"Smart Life error: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
