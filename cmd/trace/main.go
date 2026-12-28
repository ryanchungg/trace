package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"time"
)

type Result struct {
	StatusCode int
	BytesRead  int64
	Elapsed    time.Duration
}

type Sample struct {
	Number int
	Result Result
	Err    error
}

type Run struct {
	Requested int
	Samples   []Sample
	Canceled  int
	StopErr   error
}

func probe(ctx context.Context, client *http.Client, target string) (Result, error) {
	start := time.Now()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Result{}, fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{Elapsed: time.Since(start)},
			fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	bytesRead, err := io.Copy(
		io.Discard,
		io.LimitReader(resp.Body, 64*1024),
	)

	result := Result{
		StatusCode: resp.StatusCode,
		BytesRead:  bytesRead,
		Elapsed:    time.Since(start),
	}

	if err != nil {
		return result, fmt.Errorf("read response: %w", err)
	}

	return result, nil
}

// run executes one probe at a time.
// The parent context controls the entire run.
// Each child context controls one probe.
func run(
	ctx context.Context,
	client *http.Client,
	target string,
	samples int,
	interval time.Duration,
	probeTimeout time.Duration,
) Run {
	report := Run{Requested: samples}

	for number := 1; number <= samples; number++ {
		if err := ctx.Err(); err != nil {
			report.StopErr = err
			break
		}

		// Wait between requests, but allow cancellation during the wait.
		if number > 1 {
			timer := time.NewTimer(interval)

			select {
			case <-ctx.Done():
				timer.Stop()
				report.StopErr = ctx.Err()
				return report
			case <-timer.C:
			}
		}

		if err := ctx.Err(); err != nil {
			report.StopErr = err
			break
		}

		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		result, err := probe(probeCtx, client, target)

		// Capture parent cancellation before canceling the child ourselves.
		parentErr := ctx.Err()
		cancel()

		report.Samples = append(report.Samples, Sample{
			Number: number,
			Result: result,
			Err:    err,
		})

		if err != nil && parentErr != nil {
			report.Canceled++
			report.StopErr = parentErr
			break
		}
	}

	if report.StopErr == nil {
		report.StopErr = ctx.Err()
	}

	return report
}

func median(values []time.Duration) time.Duration {
	if len(values) == 0 {
		return 0
	}

	// Sort a copy so the caller's sample ordering stays unchanged.
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i] < sorted[j]
	})

	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}

	// Avoid adding two potentially large durations.
	return sorted[middle-1] +
		(sorted[middle]-sorted[middle-1])/2
}

func printReport(w io.Writer, report Run) {
	var successful []time.Duration
	errorsCount := 0

	for _, sample := range report.Samples {
		if sample.Err != nil {
			errorsCount++
			fmt.Fprintf(
				w,
				"Sample %d: ERROR after %s: %v\n",
				sample.Number,
				sample.Result.Elapsed.Round(time.Millisecond),
				sample.Err,
			)
			continue
		}

		successful = append(successful, sample.Result.Elapsed)

		fmt.Fprintf(
			w,
			"Sample %d: HTTP %d, %s, %d bytes read\n",
			sample.Number,
			sample.Result.StatusCode,
			sample.Result.Elapsed.Round(time.Millisecond),
			sample.Result.BytesRead,
		)
	}

	fmt.Fprintln(w, "\nSummary")
	fmt.Fprintf(w, "Requested: %d\n", report.Requested)
	fmt.Fprintf(w, "Started: %d\n", len(report.Samples))
	fmt.Fprintf(w, "Successful: %d\n", len(successful))
	fmt.Fprintf(w, "Failed: %d\n", errorsCount-report.Canceled)
	fmt.Fprintf(w, "Canceled: %d\n", report.Canceled)
	fmt.Fprintf(w, "Never started: %d\n",
		report.Requested-len(report.Samples))

	if len(successful) > 0 {
		minimum, maximum := successful[0], successful[0]
		for _, elapsed := range successful[1:] {
			if elapsed < minimum {
				minimum = elapsed
			}
			if elapsed > maximum {
				maximum = elapsed
			}
		}

		fmt.Fprintf(w, "Successful-sample latency (n=%d):\n",
			len(successful))
		fmt.Fprintf(w, "  Median: %s\n",
			median(successful).Round(time.Millisecond))
		fmt.Fprintf(w, "  Range: %s to %s\n",
			minimum.Round(time.Millisecond),
			maximum.Round(time.Millisecond))
	}

	if report.StopErr != nil {
		fmt.Fprintf(w, "Run stopped: %v\n", report.StopErr)
	}
}

// Returning an exit code lets deferred cleanup finish before os.Exit.
func cli() int {
	samples := flag.Int("samples", 5, "number of requests (1–100)")
	interval := flag.Duration("interval", 250*time.Millisecond,
		"pause after each request")
	timeout := flag.Duration("timeout", 5*time.Second,
		"maximum duration of one request")
	deadline := flag.Duration("deadline", 30*time.Second,
		"maximum duration of the whole run")
	format := flag.String("format", "text", "output format: text or json")
	savePath := flag.String("save", "", "save a JSON report without overwriting")
	flag.Parse()
	if *format != "text" && *format != "json" {
		fmt.Fprintln(os.Stderr, "--format must be text or json")
		return 2
	}

	if flag.NArg() != 1 ||
		*samples < 1 || *samples > 100 ||
		*interval < 0 || *timeout <= 0 || *deadline <= 0 {
		fmt.Fprintln(os.Stderr,
			"Usage: trace [--samples 5] [--timeout 5s] "+
				"[--deadline 30s] [--interval 250ms] <url>")
		return 2
	}

	target := flag.Arg(0)
	parsed, err := url.Parse(target)
	if err != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil {
		fmt.Fprintln(os.Stderr,
			"Provide an http:// or https:// URL without embedded credentials.")
		return 2
	}

	signalCtx, stop := signal.NotifyContext(
		context.Background(), os.Interrupt)
	defer stop()

	ctx, cancel := context.WithTimeout(signalCtx, *deadline)
	defer cancel()

	// Fresh connections keep samples from silently sharing a connection.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	fmt.Fprintf(os.Stderr, "Running up to %d samples...\n", *samples)

	startedAt := time.Now()
	report := run(ctx, client, target, *samples, *interval, *timeout)

	saved := buildReport(target, startedAt, ReportConfig{
		Samples:    *samples,
		IntervalUS: interval.Microseconds(),
		TimeoutUS:  timeout.Microseconds(),
		DeadlineUS: deadline.Microseconds(),
	}, report)

	if err := writeReport(os.Stdout, saved, *format); err != nil {
		fmt.Fprintln(os.Stderr, "Write report:", err)
		return 2
	}

	if *savePath != "" {
		if err := saveReport(*savePath, saved); err != nil {
			fmt.Fprintln(os.Stderr, "Save report:", err)
			return 2
		}
		fmt.Fprintln(os.Stderr, "Saved report:", *savePath)
	}

	if signalCtx.Err() != nil {
		return 130
	}
	if errors.Is(report.StopErr, context.DeadlineExceeded) {
		return 1
	}
	for _, sample := range report.Samples {
		if sample.Err != nil {
			return 1
		}
	}
	return 0
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "watch":
			os.Exit(watchCLI(os.Args[2:]))
		case "compare":
			os.Exit(compareCLI(os.Args[2:]))
		case "check":
			// Keep the existing flag-based check implementation.
			// Removing this word lets flag.Parse process the flags.
			os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
		}
	}

	os.Exit(cli())
}

func compareCLI(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr,
			"Usage: trace compare <before.json> <after.json>")
		return 2
	}

	before, err := loadReport(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Read before report:", err)
		return 2
	}

	after, err := loadReport(args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Read after report:", err)
		return 2
	}

	if err := compareReports(os.Stdout, before, after); err != nil {
		fmt.Fprintln(os.Stderr, "Compare:", err)
		return 2
	}

	return 0
}
