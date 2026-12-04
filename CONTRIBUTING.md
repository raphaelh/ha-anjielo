# Contributing

Bug reports and fixes are welcome. Open an issue first for anything larger than a fix.

## Layout

| Path                         | What                                                                  |
| ---------------------------- | --------------------------------------------------------------------- |
| `bridge/`                    | The bridge (Go): `cmd/anjielo`, and the vendored `tuya-lan` fork      |
| `anjielo_bridge/`            | The Home Assistant add-on that runs the bridge                        |
| `custom_components/anjielo/` | The integration, its translations and its dashboard cards (`www/`)    |
| `tests/`                     | Integration tests (pytest) and card tests (`tests/js`, `node --test`) |
| `tools/get_credentials.py`   | The credentials tool                                                  |

## Rules

- **One version for everything**: the add-on (`anjielo_bridge/config.yaml`), the integration
  (`manifest.json`) and the cards (`VERSION` in each `www/*-card.js`) carry the same version,
  checked by `.github/scripts/check_versions.py`. A release is a tag `vX.Y.Z`, with an entry in
  `anjielo_bridge/CHANGELOG.md`.
- **Languages**: code, comments and documentation in English; every text shown in Home Assistant in
  English and French (`translations/en.json` and `fr.json`, the cards' `TRANSLATIONS`, the add-on's
  `translations/*.yaml`). Tests check that both languages have the same keys.
- **Tests first** for a fix or new behaviour.
- **Never** commit or paste credentials, tokens, IP addresses of a real installation or captures.

## Checks

Tools: Go (version from `bridge/go.mod`), [uv](https://docs.astral.sh/uv/), Node.js 24 and
[golangci-lint](https://golangci-lint.run/) v2.

```bash
npm ci                                       # prettier and eslint (development only)
uvx pre-commit run --all-files               # format and lint: Python, JS, YAML, Markdown, shell, Dockerfile, spelling
(cd bridge && golangci-lint run ./... && go test -race ./...)
(cd bridge/tuya-lan && golangci-lint run ./... && go test -race ./...)
pip install -r requirements_test.txt && mypy && pytest
npm test                                     # card tests
```

Fuzz a parser of intercom input: `cd bridge && go test -run '^$' -fuzz '^FuzzParseZones$' -fuzztime 1m ./cmd/anjielo`.

Tool versions are pinned (`.pre-commit-config.yaml`, `package.json`, the workflows); Dependabot
proposes updates, and `uvx pre-commit autoupdate` updates the hooks.
