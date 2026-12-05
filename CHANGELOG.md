# Changelog

All notable changes to jinx-agent are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.1](https://github.com/k7airos/jinx-agent/compare/v0.1.0...v0.1.1) (2026-12-05)


### Features

* initial public release of jinx-agent v0.1.0 ([41535b4](https://github.com/k7airos/jinx-agent/commit/41535b4dbf6769659481a4e6a6ad12eb4c4aff73))
* **memory:** add FileMemoryProvider for scheduled daily markdown memory ([dab407e](https://github.com/k7airos/jinx-agent/commit/dab407e633ad17572dc39ff657cfbb639bc385ff))


### Documentation

* add primary community operations scenarios to README ([9c026dd](https://github.com/k7airos/jinx-agent/commit/9c026ddbcec6f643999d828fd7c6683cf190a6f2))

## [0.1.0] - 2026-12-02

### Features

- **runtime**: Add read-only, Go standard-library-only `jinx-agent` HTTP agent runtime with OpenAI-compatible LLM client, skill registry, web search/fetch tools, read-only MCP tool discovery, and optional Hindsight memory provider.
- **cli**: Add `-config`, `-check-config`, and `-version` flags with build-time version metadata injection via `internal/version`.
- **release**: Initial public release under Apache-2.0 with GitHub Actions CI and `release-please` version management.
