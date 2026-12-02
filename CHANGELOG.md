# Changelog

All notable changes to jinx-agent are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-12-02

### Features

- **runtime**: Add read-only, Go standard-library-only `jinx-agent` HTTP agent runtime with OpenAI-compatible LLM client, skill registry, web search/fetch tools, read-only MCP tool discovery, and optional Hindsight memory provider.
- **cli**: Add `-config`, `-check-config`, and `-version` flags with build-time version metadata injection via `internal/version`.
- **release**: Initial public release under Apache-2.0 with GitHub Actions CI and `release-please` version management.
