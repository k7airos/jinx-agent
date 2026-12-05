# jinx-agent

English | [简体中文](README.zh-CN.md)

A lightweight, read-only-by-default Go cognitive executor for [JINX](https://github.com/k7airos/jinx), purpose-built for automated community and creator operations across **WeChat groups, forums, and social/content platforms**. It provides direct stateless LLM gateway calls, declarative skill loading, bounded read-only web lookup with native `WebEvidence`, and pluggable long-term memory (`none` / `file` / `hindsight`).

## Primary Scenarios

`jinx-agent` runs behind JINX's source connectors and delivery gates to power day-to-day operations across **WeChat groups, community/technical forums (e.g. V2EX), and creator/social platforms (e.g. Bilibili)**, focusing on three core workflows:

1. **Capture High-Value Information**: Distill recurring community context, member preferences, and high-signal discussions per container via pluggable long-term memory (such as Hindsight), filtering out chat noise and untrusted chatter.
2. **Contextual User Replies**: Answer user questions, product/community FAQs, and public comment threads with low latency, declarative Skills, and verifiable read-only `web_search` / `web_fetch` (`WebEvidence`) — staying silent (`NONE`) when it should not interrupt.
3. **Feature Request & Bug Triage**: Recognize genuine user feedback, feature requests, and bug reports inside noisy threads and follow up for minimal repro details, while delegating any actual ticket/reminder writes to JINX host policies or dedicated external interfaces/MCP. Keeping `jinx-agent` strictly read-only in v1 ensures untrusted public comments can never directly mutate host files or external systems via prompt injection.

## Architecture

```text
+------------------+    POST /v1/execute     +---------------------------------------+
|  JINX Dispatcher | ----------------------> |              jinx-agent               |
|  (backends.json) | <---------------------- |  Loopback HTTP (127.0.0.1:18100)      |
+------------------+   reply + WebEvidence   |                                       |
                                             |  +---------------------------------+  |
                                             |  | Bounded Read-Only Tool Loop     |  |
                                             |  |  - web_search (DuckDuckGo)      |  |
                                             |  |  - web_fetch (SSRF-guarded)     |  |
                                             |  |  - readOnlyMCP (allowlisted)    |  |
                                             |  +---------------------------------+  |
                                             |  +----------------+ +--------------+  |
                                             |  | Declarative    | | Memory Layer |  |
                                             |  | Skills Loader  | | none /       |  |
                                             |  |                | | Hindsight    |  |
                                             |  +----------------+ +--------------+  |
                                             +-------------------+-------------------+
                                                                 |
                                              OpenAI-compatible  | /v1/chat/completions
                                                                 v
                                             +---------------------------------------+
                                             |   Magpie (built-in example gateway)   |
                                             |   http://127.0.0.1:3425               |
                                             +---------------------------------------+
```

## Why jinx-agent?

| Dimension | `jinx-agent` | Heavy External Agent Runtimes |
| --- | --- | --- |
| **Dependencies & Footprint** | Zero third-party Go modules (stdlib only); single binary, low idle RAM | Large Node/Python runtime trees, hundreds of packages, high memory overhead |
| **Security Isolation** | v1 strict read-only boundary: no shell, file-write, or outbound-send tools; MCP requires explicit allowlist + `readOnlyHint: true` | Broad host shell/filesystem permissions by default; larger attack surface |
| **Gateway & Fallback** | Built around open-source **Magpie** routing groups (`group/cheap-first`) for automatic provider fallback and clean stateless `/v1/chat/completions` | Tightly coupled to single-vendor SDKs or stateful session wrappers |
| **Web Verification (`WebEvidence`)** | `web_search` and SSRF-guarded `web_fetch` emit structured `WebEvidence` natively for JINX `model_currency` checks | Unstructured text snippets requiring brittle post-hoc scraping |
| **Memory** | Pluggable `none` (zero-overhead default), `file` (zero-server Markdown memory reader), or `hindsight` REST adapter with per-container isolation and fail-open hot path | Mandatory embedded vector DBs or coupled cloud memory services |

## Quickstart (with Magpie)

`configs/agent.example.json` ships preconfigured for open-source **Magpie** (`http://127.0.0.1:3425`, `apiKeyEnv: "MAGPIE_API_KEY"`, `defaultModel: "group/cheap-first"`) as its sole built-in LLM gateway, with `memory.provider: "none"`.

1. Start your local Magpie gateway on `127.0.0.1:3425` and export its API key:

```sh
export MAGPIE_API_KEY="your-magpie-api-key"
```

2. Validate the example configuration:

```sh
# Linux / general
go run ./cmd/jinx-agent -check-config -config ./configs/agent.example.json

# macOS (external linkmode avoids Mach-O linker issues on newer Xcode toolchains)
go run -ldflags=-linkmode=external ./cmd/jinx-agent -check-config -config ./configs/agent.example.json
```

3. Build and run (`Makefile` handles OS-specific linker flags automatically):

```sh
make build
./bin/jinx-agent -version
./bin/jinx-agent -config ./configs/agent.example.json
```

By default, `jinx-agent` listens on loopback `127.0.0.1:18100`.

## HTTP API (Loopback Only)

- `GET /health` — Returns service health, protocol version, `readOnly` flag, registered read-only tools, loaded skill count, and memory provider health.
- `GET /v1/catalog` — Returns a redacted catalog of configured models, skill summaries, read-only tools, and active memory provider (never exposes local filesystem paths or secrets).
- `POST /v1/execute` — Runs a single-turn reasoning cycle with a bounded read-only tool loop (up to `tools.maxSteps`, hard-capped at `5`), returning the model response along with structured `WebEvidence`.

## JINX `backends.json` Integration

Add a `jinx_agent` backend entry in JINX's `backends.json`:

```json
{
  "id": "local-jinx-agent",
  "kind": "jinx_agent",
  "models": [
    { "id": "group/cheap-first", "label": "Magpie Cheap-First Group" }
  ],
  "jinxAgent": {
    "url": "http://127.0.0.1:18100",
    "allowWebSearch": true,
    "allowWebFetch": true,
    "memoryMode": "none",
    "maxToolSteps": 3
  }
}
```

## Optional Long-Term Memory (`file` / `hindsight`)

`jinx-agent` defaults to `memory.provider: "none"` for zero overhead.

### File Memory (`provider: "file"`, Zero Resident Server)

To read bounded daily and weekly Markdown memory files produced out-of-band (for example by `jinx-memory-summarizer`) with no resident vector/embedding server:

1. Start from [`configs/agent.file-memory.example.json`](configs/agent.file-memory.example.json) and point `memory.file.dir` to your absolute memory root directory (`0700` dirs, `0600` files).
2. Per-container files are resolved under `<dir>/<sanitizedContainerID>/layer2/daily/YYYY-MM-DD.md` (newest-first, up to `windowDays`, default `7`) plus the latest `layer2/archive/weekly-YYYY-Www.md`, ranked under `maxItems` (default `8`) and `maxRunes` (default `2400`).
3. Symlinks and group/world-readable files (`perm & 0077 != 0`) are rejected; missing container directories fail open with empty recall, and `RetainAsync` is a no-op.

### Hindsight Memory (`provider: "hindsight"`)

To enable persistent long-term memory via [Hindsight](https://github.com/vectorize-io/hindsight):

1. Run a local Hindsight instance (default `http://127.0.0.1:8888`).
2. If you configure a custom OpenAI-compatible embeddings endpoint on the Hindsight side, make sure the environment variable includes the `_OPENAI_` segment — e.g. `HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL`.
3. Update `configs/agent.example.json` (or your local copy `configs/agent.json`, which is gitignored) to set `"provider": "hindsight"` and `"defaultMode"` as desired.

Memory banks are isolated per `containerId` (`bankPrefix` + container ID). Recall on the hot path is strictly time-bounded (`recallTimeoutMs`, fail-open), and writes are batched asynchronously on the cold path.

## Security Boundaries

- **v1 Strict Read-Only**: No shell execution, no file writes, and no outbound messaging tools are compiled into `jinx-agent`.
- **Loopback Binding**: Default listen address is `127.0.0.1:18100`; optional bearer auth can be enabled via `server.authTokenEnv`.
- **SSRF-Guarded `web_fetch`**: Blocks loopback, link-local, and private network targets, enforces response byte limits (`maxBytes`), and bounds excerpt length (`maxExcerptRunes`).
- **Allowlisted Read-Only MCP**: External MCP tools are only registered when explicitly allowlisted and advertising `readOnlyHint: true`.
- **Redacted Introspection**: `/v1/catalog` and `/health` omit local directory paths and credential values.

## Development & Versioning

```sh
make version
make check
make race
```

Releases and version bumps are automated with Google [`release-please`](https://github.com/googleapis/release-please) (`.github/workflows/release-please.yml`, `release-please-config.json`, `.release-please-manifest.json`), keeping `VERSION`, `CHANGELOG.md`, and `internal/version/version.go` synchronized on `main`.

## License

Licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for attribution details (`jinx-agent` has zero third-party Go module dependencies).
