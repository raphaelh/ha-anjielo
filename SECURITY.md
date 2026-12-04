# Security

## Reporting a vulnerability

Please report vulnerabilities **privately**, through
[GitHub's security advisories](https://github.com/raphaelh/ha-anjielo/security/advisories/new), not
in a public issue.

## Supported versions

Only the latest release gets fixes.

## What is in scope

- The bridge: its HTTP API and RTSP server (token checks), and its handling of data from the
  network (the intercom, or anything pretending to be one).
- The add-on: its options, its token file, what it exposes on the network.
- The integration and its cards: the API views, the photos and the services.
- The credentials tool: it must never store or send your Smart Life credentials anywhere but to
  Tuya's own login.

The intercom's own firmware and the Tuya cloud are out of scope.
