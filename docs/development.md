# Development

`menshen` keeps its dependency footprint small: standard library packages plus `go-toml/v2` and pure-Go `modernc.org/sqlite`.

## 1. Repository layout

```text
.
├── main.go                     # Thin CLI entrypoint & graceful HTTP server lifecycle
├── internal/
│   ├── config.go               # TOML config loading & validation
│   ├── routing.go              # [model_routes] pattern compiler, $0/$1 templates & weighted selection
│   ├── proxy.go                # HTTP API gateway, streaming proxy, failover & report handlers
│   ├── protocol.go             # Protocol abstraction (OpenAI & Anthropic)
│   ├── protocol_openai.go      # OpenAI completions/responses headers & SSE usage auditor
│   ├── protocol_anthropic.go   # Anthropic messages headers & SSE usage auditor
│   ├── normalize.go            # Single-pass top-level JSON patching & canonical SHA-256 cache key
│   ├── cache.go                # Cache eligibility & completeness guards
│   ├── sessions.go             # 4-tier prefix hash chain session indexer & timeline builder
│   ├── storage.go              # SQLite WAL persistence, async write worker & retention cleanup
│   ├── ingest.go               # /__ingest handler for captured agent exchanges (idempotent, explicit session)
│   ├── hookutil/               # Shared hook client helpers (payload, cursor/spool, HTTP ingest)
│   ├── agy/                    # Antigravity hook client (transcript mapping)
│   ├── copilot/                # GitHub Copilot CLI hook client (events.jsonl mapping)
│   └── web/                    # Embedded offline Web UI (Overview, Sessions, Logs, Route Tester, Config)
├── book.toml                   # mdBook documentation config
└── docs/
    ├── configs/
    │   ├── example.toml        # Embedded default config template (-gen-config)
    │   ├── menshen.service     # Linux systemd service unit
    │   └── net.liujiacai.menshen.plist
    ├── landing.html            # Project landing page
    ├── install.sh              # Release installer script
    ├── SUMMARY.md              # mdBook table of contents
    ├── *.md                    # mdBook documentation chapters
    └── internals/              # Architecture & design docs
```

## 2. Common `Makefile` commands

```bash
# Build ./menshen binary with version ldflags
make build

# Format all Go files
make fmt

# Run go vet static checks
make vet

# Run full unit test suite
make test

# Build / preview mdBook documentation locally (requires mdbook)
make docs
make docs-serve
```

## 3. Performance benchmarking

Micro-benchmarks in `internal/perf_bench_test.go` cover the proxy hot paths:

| Benchmark | Focus Area |
| :--- | :--- |
| `BenchmarkAnalyzeRequestNoOverride` | Baseline top-level JSON decode and canonical `CacheKey` hashing |
| `BenchmarkAnalyzeRequestModelOverride` | Raw-byte JSON splicing when rewriting `"model"` |
| `BenchmarkExtractUsageNoUsage` | Fast-path short-circuiting (`bytes.Contains`) on SSE chunks |
| `BenchmarkSSEExtractorStream` | 100-chunk SSE stream line splitting and buffer reuse |
| `BenchmarkAnalyzeBigNoOverride` | Scaling across 200-message payloads without model rewrite |
| `BenchmarkAnalyzeBigModelOverride` | Rewriting `"model"` on 200-message payloads without re-encoding `messages` |

### Running benchmarks

```bash
# Run all benchmarks with memory allocation stats (skipping unit tests)
go test -run=^$ -bench=. -benchmem ./internal

# Stabilize numbers for benchstat comparison
go test -run=^$ -bench=. -benchmem -benchtime=3s -count=5 ./internal > new.txt
```

### Comparing with `benchstat`

```bash
go install golang.org/x/perf/cmd/benchstat@latest
benchstat old.txt new.txt
```

### CPU and memory profiling (`pprof`)

```bash
go test -run=^$ -bench=BenchmarkAnalyzeBig -benchmem \
  -cpuprofile=cpu.pprof -memprofile=mem.pprof ./internal

go tool pprof -http=:8082 cpu.pprof
```
