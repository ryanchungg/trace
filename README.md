# Trace

**See where a connection spends its time—and where it fails.**

Trace is a local network diagnostic CLI written in Go. It records DNS lookups, TCP connection attempts, TLS handshakes, and HTTP response timing, then turns those observations into readable reports. Check an API, monitor intermittent failures, compare saved runs, or investigate differences between IPv4 and IPv6.

No account, hosted backend, or paid API required.

## Features

- **Request tracing:** inspect DNS, TCP, TLS, response waiting, and body-read timing, including individual connection attempts and the selected peer.
- **Repeated checks:** collect samples with per-request and overall deadlines, success counts, and median/range summaries.
- **Failure classification:** distinguish DNS errors, refused connections, certificate verification failures, body-read errors, and timeouts when the evidence supports it.
- **Watch mode:** scheduled checks with bounded history, skipped-cycle tracking, optional JSONL recording, and graceful cancellation.
- **Before/after comparisons:** compare saved reports for the same target with matching settings, platform, and Go version.
- **IPv4/IPv6 experiments:** alternate which address family goes first while preserving the hostname and normal HTTPS certificate verification.
- **Evidence-based findings:** explain timeouts, mixed outcomes, HTTP error responses, and address-family mismatches using deterministic rules.

## Quick start

Install the Go version specified in [`go.mod`](go.mod) or a compatible newer version, then build from source:

```bash
git clone https://github.com/ryanchungg/trace.git
cd trace
mkdir -p bin
go build -trimpath -o bin/trace ./cmd/trace
./bin/trace check --samples 3 https://example.com
```

**Place flags before the URL.** Examples below assume you are in the repository root.

## Usage

### Check a connection

```bash
./bin/trace check --samples 5 --timeout 5s --deadline 30s https://example.com
```

A single-sample report looks like this, with illustrative timings:

```text
Target: https://example.com
Sample 1: HTTP 200, 68.473ms, 577 bytes read
  HTTP proxy configured: false
  Peer: 104.20.23.154:443; connection reused: false
  Protocol: HTTP/1.1
  dns            observed    17.732ms
  tcp            observed    7.534ms (tcp 104.20.23.154:443)
  tls            observed    28.976ms
  response_wait  observed    13.231ms
  body           observed    91µs
```

| Measurement | Meaning |
| --- | --- |
| `dns` | Observed hostname-resolution duration. |
| `tcp` | A connection attempt, including its address and outcome. |
| `tls` | TLS handshake duration and outcome. |
| `response_wait` | Time from successful request-write notification to the first response byte, when both events are observed in that order. |
| `body` | Time spent reading the response, up to the 64 KiB bound. |

Reports distinguish observed, failed, skipped, and unavailable phases. Missing measurements are never inserted as zero-duration successes. Events can overlap, so phase durations are not guaranteed to add up exactly to total elapsed time.

### Save and compare reports

```bash
./bin/trace check --samples 5 --save /tmp/trace-before.json https://example.com
./bin/trace check --samples 5 --save /tmp/trace-after.json https://example.com
./bin/trace compare /tmp/trace-before.json /tmp/trace-after.json
```

For a before/after experiment, repeat the exact URL and settings after making the change you want to investigate. Comparisons show success counts, run states, and successful-sample median latency. Existing report files are not overwritten.

To print structured output instead:

```bash
./bin/trace check --format json https://example.com
```

### Monitor over time

```bash
./bin/trace watch --interval 5s --duration 10m --window 20 https://example.com
```

Watch mode schedules cycles without overlapping them. If a cycle runs past a scheduled start, Trace skips that opportunity rather than building a backlog. The final summary reports total cycles and request counts for the retained window. Press Ctrl+C to stop and print a partial summary.

Record each cycle to a new, size-bounded JSONL file:

```bash
./bin/trace watch --interval 5s --duration 10m \
  --record /tmp/trace-watch.jsonl --max-bytes 10485760 \
  https://example.com
```

### Compare IPv4 and IPv6

```bash
./bin/trace family --samples 3 https://example.com
```

Each round checks both families, reversing the order on alternate rounds. Trace produces detailed reports for each family and a combined summary. For example:

```text
Address-family comparison
ipv4: 3/3 started requests succeeded; median 101.582ms
ipv6: 0/3 started requests succeeded; median unavailable

Finding: ipv4 succeeded, but none of the started ipv6 requests succeeded.
Inspect the failed phases; this does not establish the responsible component.
```

The command requires a hostname and a known direct connection rather than an applicable HTTP proxy. The address family is selected at dialing time; the original hostname is retained for HTTP routing and TLS verification.

Export the experiment as JSON:

```bash
./bin/trace family --samples 3 --format json https://example.com > /tmp/trace-family.json
```

### Inspect the build

```bash
./bin/trace version
```

This prints the version, commit, Go version, and platform. Local builds default to `dev` and `unknown`; CI builds embed their commit ID.

## Command defaults

| Setting | `check` | `watch` | `family` |
| --- | --- | --- | --- |
| Samples | 5 | 1 per cycle | 3 per address family |
| Request timeout | 5 seconds | 5 seconds | 5 seconds |
| Overall/cycle deadline | 30 seconds overall | 30 seconds per cycle | 30 seconds overall |
| Interval | 250 ms between requests | 30 seconds between scheduled cycle starts | 250 ms between paired rounds |
| Watch duration | — | 10 minutes | — |
| Retained history | Current run | 20 recent cycles | Current experiment |

Watch recording defaults to a 10 MiB file cap. Requests use fresh HTTP/1.1 connections, normal certificate verification, a bounded response read, and no redirect following. Fresh connections do not imply uncached DNS.

## Reading the results

- **Successful** means the bounded HTTP exchange completed. A received HTTP 503 is a successful exchange with an HTTP-error finding, distinct from a connection failure.
- **Run state: complete** means execution finished; inspect success/failure counts separately.
- **Medians and ranges** include successful samples only. Failed and canceled requests remain visible in the counts and individual observations.
- **Unknown failure stage** means the available evidence does not support a more specific classification.
- **No diagnostic rule matched** means no current rule fired, not that every aspect of the connection was validated.
- **Proxy and VPN behavior:** checks follow applicable OS routing and HTTP proxy configuration. Proxy presence is reported; VPN routing is not inferred from proxy settings.

The three output formats serve different purposes:

| Output | Format | Consumer |
| --- | --- | --- |
| Saved `check` report | Versioned JSON, schema 2 | `trace compare` or external tooling |
| Watch recording | JSONL, one report per line | External tooling or scripts |
| Family experiment | JSON comparison document | External tooling or scripts |

`compare` accepts individual check reports. Hostnames, paths, and peer addresses remain visible in reports; URL query values and fragments are omitted from the displayed target. The target fingerprint supports exact-URL matching and is not encryption or anonymization. Response bodies are not stored.

## Under the hood

Trace runs in one local process and uses Go's standard library without third-party Go dependencies.

| Component | Responsibility |
| --- | --- |
| [`main.go`](cmd/trace/main.go) | Command dispatch, sequential sampling, contexts, and partial results. |
| [`tracing.go`](cmd/trace/tracing.go) | HTTP trace callbacks, per-attempt measurements, synchronized recording, and frozen snapshots. |
| [`client.go`](cmd/trace/client.go) | Shared transport policy, proxy inspection, skip reasons, and typed error classification. |
| [`report.go`](cmd/trace/report.go) | Statistics, deterministic findings, report rendering, versioned JSON, safe saves, and comparisons. |
| [`watch.go`](cmd/trace/watch.go) | Scheduled cycles, bounded history, and size-limited recording. |
| [`family.go`](cmd/trace/family.go) | Paired IPv4/IPv6 experiments and comparative findings. |

Each request receives a deadline-bound context. Trace callbacks record events under a mutex, and final snapshots are isolated from late callbacks. Analysis runs on collected observations. Findings are rule-based and require no language model or external inference API.

## Development and testing

```bash
gofmt -w ./cmd
go vet ./...
go test -count=1 -timeout 30s ./...
go test -race -count=1 -timeout 60s ./...
```

Tests use loopback fixtures for delayed headers, stalled bodies, certificate verification errors, cancellation, connection attempts, report handling, and address-family behavior. The IPv6 listener test skips when IPv6 loopback is unavailable. Public internet access is not required for the normal test suite.

For a manual demo, start the fixture server in a separate terminal:

```bash
go run ./cmd/testserver
```

Then exercise success, a delayed response, a timeout, and an HTTP error:

```bash
./bin/trace check --samples 1 http://127.0.0.1:8080/fast
./bin/trace check --samples 1 http://127.0.0.1:8080/slow
./bin/trace check --samples 1 --timeout 1s http://127.0.0.1:8080/slow
./bin/trace check --samples 1 http://127.0.0.1:8080/unavailable
```

## Performance and resource validation

Local validation was performed on an Apple M3, macOS arm64, with Go 1.27.5.

| Check | Observed result |
| --- | --- |
| Healthy-endpoint soak | 30 minutes, 1,800 cycles, zero failed/canceled requests, zero skipped starts. |
| Bounded history | Final watch window retained 20 cycles. |
| Resident memory snapshots | Approximately 5.75–6.80 MiB across four readings during that run. |
| Open file descriptors | 6 at each sampled reading. |
| Cancellation cleanup | 200 canceled requests verified to release their probes and server handlers. |
| Automatic shutdown | Exit status 0 after the healthy soak test. |

These results describe the tested local workload, not a universal latency or leak-freedom guarantee.

Run the benchmarks:

```bash
go test ./cmd/trace -run '^$' \
  -bench 'Benchmark(LocalProbe|TraceRecorder|ReportJSON)$' \
  -benchmem -benchtime=2s -count=3
```

`BenchmarkLocalProbe` includes both the client and local server, fresh-connection handling, tracing, and response reading. The recorder and JSON benchmarks isolate smaller operations. Fixed-3,000-request CPU and allocation profiling runs were also completed as part of local validation.

For bounded profiling:

```bash
mkdir -p profiles
go test ./cmd/trace -run '^$' -bench '^BenchmarkLocalProbe$' \
  -benchtime=3000x -count=1 -cpuprofile profiles/cpu.prof \
  -o profiles/trace-cpu.test \
  && go tool pprof -top profiles/trace-cpu.test profiles/cpu.prof
```

The [CI workflow](.github/workflows/ci.yml) runs formatting checks, vet, tests, race checks, and native builds on macOS and Ubuntu. It packages executables with SHA-256 checksums as downloadable [Actions artifacts](https://github.com/ryanchungg/trace/actions).

## What's next

- Broader platform coverage and installation packaging.
- Richer stage-aware findings, including more actionable routing-error categories.
- Explicit connection-reuse and HTTP/2 experiments.
- Further controlled performance investigation and cross-platform resource testing.
