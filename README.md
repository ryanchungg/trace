# Trace

A free, local network diagnostic CLI that helps explain why a connection is slow or failing.

Trace is being built in Go to observe DNS resolution, TCP connection attempts, TLS negotiation, and HTTP responses. The goal is to replace scattered timing commands with a readable report: what happened, which observations support the finding, and what to check next.

**Status: planning stage.** This repository currently contains the project plan. The commands and output below describe intended behavior and are not available yet.

## What Trace will do

- Break an HTTP/HTTPS request into observable network stages.
- Repeat probes to distinguish recurring behavior from a single unusual result.
- Report failures with their observed stage and supporting evidence.
- Save local JSON reports and compare equivalent runs before and after a change.
- Eventually monitor intermittent problems and compare IPv4/IPv6 or fresh/reused connections.

For example, if DNS resolution is consistently slow but connections complete quickly afterward, Trace should report that DNS contributed most of the observed delay. It should not claim that the ISP is at fault without evidence.

## Planned usage

```sh
trace check https://example.com
trace check https://example.com --samples 10 --save before.json
trace check https://example.com --format json
trace compare before.json after.json
```

Example report with illustrative measurements:

| Stage | Median duration | Result |
| --- | ---: | --- |
| DNS lookup | 820 ms | Observed in 5 samples |
| TCP connection | 24 ms | Successful |
| TLS handshake | 38 ms | Successful |
| Request written to first response byte | 62 ms | Successful |

> DNS resolution contributed most of the measured delay. Connection setup and HTTPS negotiation were consistently faster. Repeat on another network to help narrow down the cause.

Trace will measure a bounded HTTP exchange, not load a complete page in a browser. It will not execute JavaScript or download every page asset.

## How it works

Trace runs as one process on the user's computer. No hosted backend, account, or database server is required.

| Component | Responsibility |
| --- | --- |
| CLI | Validate URLs and flags, handle signals, choose the exit status. |
| Runner | Schedule probes, enforce deadlines, collect partial results, and join workers. |
| Probe | Make a real HTTP request and record synchronized trace events. |
| Analyzer | Compute statistics and apply evidence-based diagnostic rules. |
| Reporter | Produce readable terminal output or structured JSON. |
| Store | Read and safely save versioned local reports. |
| Failure lab | Reproduce controlled failures for tests and demonstrations. |

The runner starts a probe. The probe uses Go's HTTP client with tracing hooks to record lookup, connection, handshake, and response events. It reads a limited part of the response, closes resources, and returns a finalized observation snapshot. The analyzer works only on those observations and never makes its own network requests.

## Technology

| Area | Planned choice |
| --- | --- |
| Language | Go, with the selected supported release pinned in `go.mod` and CI. |
| Command interface | Cobra. |
| Networking | `net`, `net/http`, `net/http/httptrace`, and normal TLS verification. |
| Concurrency and cancellation | Goroutines, channels, `sync`, `context`, and `os/signal`. |
| Reports | `encoding/json`, local files, and plain terminal tables. |
| Tests | `testing`, `net/http/httptest`, and controlled local fixtures. |
| Performance | Go benchmarks, `runtime/pprof`, and the race detector. |
| Automation | GitHub Actions for checks and supported-platform builds. |
| Optional advanced lab | An isolated Linux environment with `tc netem`. |

## Measurement principles

- **Record evidence before drawing conclusions.** Findings include observations, limitations, and a next step.
- **Missing is not zero.** Skipped or unavailable stages must not appear as instant successes.
- **Preserve connection attempts.** IPv4/IPv6 attempts can overlap; one global TCP timestamp is insufficient.
- **Treat callbacks as concurrent.** Protect recorder state and make snapshots safe from late callbacks.
- **Do not force timings into a sum.** Overlapping events and transport behavior can prevent a clean additive breakdown.
- **Separate HTTP status from connection failure.** Receiving HTTP 503 is different from failing to connect.
- **Call failures what they are.** Failed requests are not a direct measurement of packet loss.
- **Respect existing networking.** Requests follow applicable OS routing and configured proxy behavior. A VPN changes the observed path; it is not automatically the cause of a failure.
- **Limit work.** Bound request duration, response reads, concurrency, and retained history.

## Initial scope and defaults

Version 0.1 will check one explicit HTTP/HTTPS URL, make GET requests without supplied credentials, and use fresh HTTP/1.1 connections. Fresh connections do not guarantee uncached DNS.

| Setting | Initial design default |
| --- | --- |
| Samples | 5, with a configurable range of 1–100. |
| Per-target concurrency | 1. |
| Gap between samples | 250 ms after completion. |
| Overall deadline | 30 seconds. |
| Per-probe deadline | 5 seconds, including the bounded body read. |
| Response read limit | 64 KiB. |
| Redirects | Report without following. |
| Persistence | Save only when explicitly requested. |

These are proposed defaults to validate, not measured performance guarantees. JSON will use explicit duration units and schema versions. Reports will omit response bodies, credentials, and URL query values. Hostnames and addresses may still be sensitive when sharing a report.

Version 0.1 will not include packet capture, traceroute, bandwidth tests, gaming telemetry, automatic network changes, or AI diagnoses. It cannot conclusively identify the responsible ISP, router, or remote component from HTTP observations alone.

## Milestones

### M0: Foundations and measurement contract

**Goal:** build one tiny local request experiment and define what the measurements mean before implementing the diagnostic engine.

- Initialize the Go module and a minimal CLI entry point.
- Learn the Go primitives needed here: structs, errors, interfaces, `defer`, goroutines, channels, and contexts.
- Start a local HTTP server and make one timed request against it.
- Write `docs/measurement-contract.md`: phase definitions, duration units, missing states, deadlines, and completion counts.
- Add a local smoke test that does not depend on public internet access.

**Done when:** the project builds, the local smoke test passes, and the contract distinguishes a received HTTP error response from a transport failure. Cancellation and body-read deadlines should be understood before adding parallel execution.

### M1: One correctly traced request

Implement the `check` command, synchronized trace recording, connection-attempt tracking, bounded body reads, and structured errors. Build local fixtures for success, delayed headers, stalled bodies, and TLS verification failure.

**Done when:** the fixtures are classified correctly, skipped phases stay explicit, and callbacks cannot race with the final report.

### M2: Repeated probes and reliable shutdown

Add samples, spacing, deadlines, summaries, Ctrl+C, and partial results.

**Done when:** short runs report accurate counts and cancellation cleans up work without hanging or sustained resource growth.

### M3: Explain, save, and compare

Add deterministic findings, versioned JSON, safe no-overwrite saves, and compatible before/after comparisons.

**Done when:** a new user can reproduce the local failure demo, save a sanitized report, and understand the observations. This is the first useful release.

### M4: Watch mode

Add intermittent monitoring with bounded retention, no overlapping cycles by default, and predictable shutdown.

### M5: Deeper connection experiments

Start with explicit IPv4/IPv6 comparisons, preserving the hostname and normal certificate verification. Connection reuse and HTTP/2 can follow as separately labeled experiment modes.

### M6: Profile and distribute

Measure CPU, allocations, memory trends, and cancellation behavior on reproducible local workloads. Test macOS and Linux builds and publish release binaries with installation instructions. Record real evidence before claiming speedups or scale.

## Testing strategy

Normal tests will use loopback servers and ephemeral ports. Public internet checks will be optional smoke tests, not CI dependencies.

| Scenario | Expected observation |
| --- | --- |
| Delayed response headers | Delay or timeout before headers complete. |
| Headers arrive, body stalls | Body-read failure rather than header timeout. |
| Certificate cannot be verified | TLS verification failure with verification still enabled. |
| HTTP 503 | HTTP response received; distinct from connection failure. |
| Response exceeds the read cap | Bounded read with no false claim of full completion. |
| Cancellation during a request | Partial report and clean worker shutdown. |
| Missing or late trace events | Safe snapshots and explicit unavailable measurements. |
| Incompatible saved reports | Clear comparison error rather than misleading numbers. |

Timing tests will allow scheduler tolerance. Optional Linux network-emulation tests will run separately in an isolated lab.

## References

- [Go HTTP tracing](https://pkg.go.dev/net/http/httptrace)
- [HTTP transport configuration](https://pkg.go.dev/net/http#Transport)
- [Context deadlines and cancellation](https://pkg.go.dev/context)
- [Local HTTP test servers](https://pkg.go.dev/net/http/httptest)
- [Go race detector](https://go.dev/doc/articles/race_detector)
- [Cobra](https://github.com/spf13/cobra)

## Development

Implementation has not started, so there are no installation or run instructions yet. The first task is M0: one working local request and a clear measurement contract.
