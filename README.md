# cpa-kaname

[中文文档](./README.zh-CN.md)

A downstream API key, weekly quota, and real-time token usage management plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (v8 native plugin ABI), featuring an embedded web UI styled to match the CPA Management Center (Warm Paper / Pure White / Dark themes).

## Features

- **Unified Weekly Quota & Per-Key Multipliers**: Set one global `1x` weekly USD base (reset every Monday 00:00 `Asia/Shanghai`). Assign each key `1x`, `0x` (unlimited while still accounting), or any decimal multiplier; quota edits take effect immediately without resetting used spend.
- **Zero Boilerplate Model Access**: All upstream models are available by default without maintaining per-key alias lists. Optionally restrict allowed/blocked models (supports prefix wildcards like `gpt-5*`), per-key RPM, credential tier/group (`pro`, `team`, `free`, etc.), and allowed upstream accounts.
- **Non-Exclusive Frontend Auth**: Never intercepts requests when no keys are configured, when a request has no API key, or when a request uses CPA native `api-keys` or another plugin's key.
- **Interactive Token Usage Analytics**: Slide-over token detail drawer and global usage overview with `1h / 2h / 6h / 24h / 7d` 5-minute time-series histograms (hover & keyboard navigation, failure bands, 4-way token breakdown, and per-model split).
- **Cache-Aware Pricing Table**: Distinguishes OpenAI/Codex/Gemini (cached tokens as a subset of input) from Claude (additive input + cache read/write), with exact, date-stripped, and prefix wildcard matching plus per-call pricing.
- **Dedicated Personal Usage Lookup View**: Look up one token's remaining weekly quota and usage history by entering its full `cpa_…` key via the dedicated page (backed by the management-authenticated `POST /v0/management/plugins/cpa-kaname/personal-usage` route, reusing the CPA panel management session on the same origin while keeping `/v0/resource/plugins/...` strictly static-only):
  ```text
  https://<your-cpa-host>/v0/resource/plugins/cpa-kaname/index.html?view=my-usage
  ```
- **Seamless CPA Panel Integration**: Automatically reuses the CPA Management Center's saved management key (`enc::v2::` and `enc::v1::`), syncs panel theme (`light` / `white` / `dark`) and language (`zh-CN` / `zh-TW` / `en` / `ru`), and supports subpath reverse proxies.
- **One-Click Migration from `cpa-key-policy`**: Import existing `cpa-key-policy-state.json` preserving SHA-256 key hashes (zero client key rotation required; plaintext keys automatically backfill on next authenticated request so they become copyable).

## Installation

### Option 1: GitHub Releases / CLIProxyAPI Plugins Store

Download the platform zip from [Releases](https://github.com/noroot777/cpa-kaname/releases) (or install directly from the CPA Plugins Store once listed), extract `cpa-kaname.so` / `.dylib` / `.dll` into your CPA `plugins/<os>/<arch>/` directory, and enable it in `config.yaml`:

```yaml
plugins:
  enabled: true
  dir: "/data/plugins"
  configs:
    cpa-kaname:
      enabled: true
      state_file: "/data/state/cpa-kaname-state.json"
      base_weekly_usd: 50
      global_weighted_round_robin: true
```

### Option 2: Build from Source

```bash
# Run Go and frontend tests
make test

# Build embedded single-file UI
make web-build

# Build linux/amd64 .so natively on Linux
make build-linux-amd64

# Or cross-compile linux/amd64 .so via Docker (macOS / Windows)
make docker-build-linux-amd64
```

## Local UI Preview (Mock Mode)

```bash
cd web
npm install
npm run dev:mock
```

## License

[MIT](./LICENSE)
