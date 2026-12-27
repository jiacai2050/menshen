# Changelog

## v1.7.1 (2026-12-27)

### Added

- **Dashboard keyboard navigation**: Added Vim-style shortcuts on Logs and Sessions (`j`/`k` focus, `Enter` open, `o` toggle, `c` collapse, `G`/`gg` jump, `1`/`2` tabs, `J`/`K` switch, `/` search, `Esc` close, `?` help modal), along with improved header wrapping and step role labels.

### Fixed

- **Copilot CLI hook capture**: Grouped subagent hooks under the parent session by parsing `session.start` `sessionId` from the transcript (with safe fallback to stdin session ID), preventing duplicate or fragmented session capture.

## v1.7.0 (2026-12-19)

### Added

- **Agent Hook Capture (`POST /__ingest`)**: Capture calls from agents that can't use a custom base URL, grouped into the same dashboard and sessions view:
  - **Antigravity** (`menshen -agy-hook`)
  - **GitHub Copilot CLI** (`menshen -copilot-hook`) with real latency (`duration_ms`)
- **Dashboard health, latency & cache savings**:
  - Overview shows `Tokens saved`, `Cache hits` with hit rate, and fresh vs cached prompt tokens.
  - Provider and model tables add `Saved`, error rate (`429`/`499` breakdown on hover), and `p50`/`p95` latency.
  - **Logs**: **Copy cURL** button in log detail (uses `MENSHEN_BASE_URL` / `MENSHEN_TOKEN` placeholders).
  - **Sessions**: collapsible turns, **Errors** and **Provider** filters, and a **Latest ↓** jump button.
- **Allowlisted endpoint routing** and bilingual README / landing page (`README.zh-CN.md`).

### Fixed

- Complete SSE streams closed by the client after `[DONE]` are now recorded as `200` instead of `499`.
- Cache replays no longer duplicate session turns.
- Fixed `Chart is not defined` on Overview, broken Markdown/JSON export in Sessions, empty-window errors on Overview, and 4-column layout regression on Config page.
- Fixed `/docs/` showing the landing page instead of the mdBook documentation.
- Fixed subagent session titles showing `/antigravity/transcript` in Antigravity capture.
- Corrected provider `base_url` examples and client paths in docs.

## v1.6.0 (2026-12-12)

### Breaking Changes

- **Config format overhaul.** Migration map from v1.5.x:
  - Routing: `providers[].model` / `providers[].weight` are replaced by `[model_routes]` (pattern → targets with `provider`, `model`, `weight`). Required with multiple providers; a single provider auto-routes `"*"`.
  - `[web] listen` → top-level `dashboard_listen`.
  - `[upstream]` removed: `timeout` moves to each `[providers.<name>]`; `max_idle_conns_per_host` is gone (fixed at 8).
  - `[failover]` removed: failover is always enabled.
  - `[logging]` removed: request/response bodies are always persisted; `verbose` controls payload logging to stdout.
  - `[storage.sqlite] path` → `[storage] path`.
- **Duration and size fields now require unit strings.** `providers.<name>.timeout` and `cache.max_age` accept Go duration strings only (`"300s"`, `"5m"`, `"1h30m"`); `cache.max_body_bytes` accepts size strings only (`"5MB"`, `"512KB"`), case-insensitive and 1024-based. Plain integers are rejected at load time with a hint.
- **`/provider/<name>` pinning removed.** Such paths are now transparent passthrough (forwarded unchanged). The route-test `provider` query parameter and the Route Tester pin selector are gone.

### Added

- **Model routing (`[model_routes]`)**: exact keys beat wildcards, wildcards rank by literal character count, `"*"` is the catch-all (omit it for an allowlist). Target `model` templates support `$0` (full model) and `$1`/`${N}` wildcard captures, validated at startup. Positive weights split traffic; `weight = 0` targets are failover-only cold standby.
- **Sessions**: coding-agent conversations are grouped automatically via a 4-tier prefix hash chain (survives restarts, multi-day pauses, model switches, and context compactions). New session workspace UI with deduplicated timelines, permalinks, and Markdown/JSON export. Existing databases are backfilled on startup.
- **Dashboard**: Route Tester page (`/routes`, `GET /__report/route-test`) for dry-running routing decisions; effective config viewer (`/config`) with masked secrets and copyable TOML; server-side log search, status-class filter, and pagination (`q`, `status`, `limit`, `offset`, total count); deletion of single log entries and whole sessions (`DELETE /__report/log`, `DELETE /__report/session-detail`) with cascade cleanup; Overview auto-refresh (30s) and time-window URL sync.
- **Documentation**: mdBook documentation site under `docs/src` and a redesigned landing page. Config templates moved to `docs/configs`; release archives still ship them under `configs/`.

### Changed

- Dashboard robustness and polish: inline error banners replace silent failures and `alert()`; clipboard copy works over plain-HTTP LAN (execCommand fallback); size/duration display unified (1024-based units, human-readable TTL); shared nav/footer partials and common JS helpers across pages; Chart.js deferred; unused Pico CSS removed (binary −83 KB); tab buttons expose `aria-selected`.
- Report API `days` parameter is clamped to 1–365 (invalid or larger values fall back to 14).
- `GET /__report/logs` now returns a page object `{entries, total}` instead of a bare array.

### Fixed

- Sessions: corrected prefix-hash matching and startup backfill of legacy requests.

## v1.5.0 (2026-10-23)

### Breaking Changes
- Project renamed from `ai-menshen` to `menshen`: module path, binary name, service files (`menshen.service`, `net.liujiacai.menshen.plist`), and install script all follow the new name. Existing installs need to update service/unit files and call the new `menshen` binary.

### Added
- **Anthropic Messages Support**: New `Protocol` abstraction supporting multiple LLM API formats. Requests to `/messages` and `/v1/messages` are proxied natively in the Anthropic format, with usage extraction, audit log storage, and dashboard previews (thinking blocks, tool use, system prompts) rendered correctly.
- **Protocol Capability Routing**: Providers declare `capabilities` (`openai-completions`, `anthropic-messages`, default `openai-completions`). Requests are load-balanced only across providers supporting the matched capability, and failover stays strictly within that set. Explicit `/provider/<name>` selection validates capability and returns HTTP `400` on mismatch (cache miss).

### Changed
- Failover is refactored into a single centralized path and is now context-aware: retries stop as soon as the client disconnects.

### Fixed
- 502 responses now keep the upstream error cause: it is appended to the `[502]` ERROR log line and stored as the response body in the audit log. Previously the cause was dropped when failover did not run (explicit `/provider/<name>`, failover disabled, or a single provider).

## v1.4.0 (2026-10-17)

### Breaking Changes
- `providers` configuration changed from `[[providers]]` array to named TOML tables (`[providers.<name>]`). Names must match `[A-Za-z0-9_-]+` and be unique.

### Added
- **Named Providers & Pinning**: Providers are now identified by name in logs, database (`request_logs.provider`), and dashboard. Added `/provider/<name>/...` path prefix for explicit provider routing.
- **Enhanced Dashboard**:
  - Audit Logs: detailed inspector with permalinks (`/logs/<id>`), structured message viewer with reasoning/tools folding, and quick search/filter.
  - Overview: added Requests Trend chart alongside Tokens Trend, plus Model & Provider usage breakdowns.
  - Native Auto Dark Mode support and extracted `/assets/app.css`.
- Support tracking client-canceled requests (logged as HTTP 499).

### Changed
- Failover order is now deterministic: heaviest weight first, ties broken by provider name.
- Performance: optimized SSE usage extraction (~6-7x faster), zero-copy payload rewrites, and startup URL pre-parsing.

## v1.3.0 (2026-04-19)

### Added
- Configurable upstream failover via `[failover] enable` (default `true`)
- Retry/failover now also covers selected upstream `4xx` responses (`401`, `403`, `404`, `408`, `413`, `422`, `429`) in addition to network errors and `5xx`
- Per-provider upstream proxy support
- Weighted provider selection using `providers[].weight` for load distribution

### Changed
- Updated README documentation for gateway usage and macOS background service setup

## v1.2.0 (2026-03-29)

### Added
- **Passthrough Mode**: Silent proxying for non-auditable routes (e.g., non-completion APIs) to reduce storage noise and overhead
- **Stream Caching**: Full support for caching and replaying SSE (Server-Sent Events) responses for `/chat/completions` and `/completions`
- **Installation Proxy**: Added `--china` flag to `install.sh` to use a proxy for downloads in China
- Automatic injection of `stream_options = { "include_usage": true }` for stream requests when the client does not provide it, ensuring usage data is captured

### Changed
- **Breaking**: Config section `[http_client]` renamed to `[upstream]` to better reflect its role in proxying
- **Storage**: Response bodies are now stored as `BLOB` in SQLite for better performance and non-UTF-8 compatibility

### Fixed
- Stream response logging: Ensure partial/failed streams are marked as `502` or `206` to prevent incorrect cache hits

## v1.1.0 (2026-03-27)

### Changed
- **Breaking**: `[storage]` config restructured — `sqlite_path` moved to `[storage.sqlite] path`
- `[cache]` `max_body_bytes` default changed from 1 MiB to 5 MiB
- `[cache]` `enable` default is now `true` (matching README)
- `main.go` refactored: extracted `run()` function so `defer storage.Close()` always executes
- Simplified graceful shutdown logic in `main.go`
- `Storage.Close()` guarded with `atomic.Bool` to prevent panic on concurrent sends
- `docs/plan.md` renamed to `docs/roadmap.md`, removed completed items

### Added
- `[http_client]` config section with `timeout` for upstream request timeout (default 300s, 0 = no limit)
- `[cache]` `max_age` option for cache TTL (seconds, 0 = never expire)
- `[logging]` section: `log_request_body` and `log_response_body` to control body persistence
- `logInfo` / `logError` helpers with `[INFO]` / `[ERROR]` prefixes
- Request ID (`[req-xxx]`) in all proxy log messages for traceability
- Upstream error logs now include elapsed time

### Fixed
- `storage.Close()` could panic if `SaveExchange` raced with channel close

## v1.0.1 (2026-03-26)

### Added
- Cache TTL support (`max_age` in `[cache]`)
- Restructured config: `[storage.sqlite]` nested config with env var support for `path`
- Automatic log retention via background worker (`retention_days`)
- Configurable authentication for proxy (Bearer) and dashboard (Basic Auth)
- Updated `README.md` and `configs/example.toml` with all new options
