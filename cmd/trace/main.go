package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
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
	Trace      *RequestTrace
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

func probe(
	ctx context.Context,
	client *http.Client,
	target string,
) (Result, error) {
	result, err := traceRequest(ctx, client, target)
	annotateTrace(result.Trace, client, target, err)
	return result, err
}

// Execute one probe at a time.
// The parent context controls the run.
// Each child context controls an individual request.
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

	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i] < sorted[j]
	})

	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}

	return sorted[middle-1] +
		(sorted[middle]-sorted[middle-1])/2
}

func cli() int {
	samples := flag.Int(
		"samples", 5,
		"number of requests (1–100)",
	)
	interval := flag.Duration(
		"interval", 250*time.Millisecond,
		"pause after each request",
	)
	timeout := flag.Duration(
		"timeout", 5*time.Second,
		"maximum duration of one request",
	)
	deadline := flag.Duration(
		"deadline", 30*time.Second,
		"maximum duration of the whole run",
	)
	format := flag.String(
		"format", "text",
		"output format: text or json",
	)
	savePath := flag.String(
		"save", "",
		"save a JSON report without overwriting",
	)

	flag.Parse()

	if *format != "text" && *format != "json" {
		fmt.Fprintln(os.Stderr, "--format must be text or json")
		return 2
	}

	if flag.NArg() != 1 ||
		*samples < 1 || *samples > 100 ||
		*interval < 0 || *timeout <= 0 || *deadline <= 0 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: trace check [--samples 5] [--timeout 5s] "+
				"[--deadline 30s] [--interval 250ms] <url>",
		)
		return 2
	}

	target := flag.Arg(0)
	parsed, err := url.Parse(target)

	if err != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil {
		fmt.Fprintln(
			os.Stderr,
			"Provide an HTTP/HTTPS URL without embedded credentials.",
		)
		return 2
	}

	signalCtx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
	)
	defer stop()

	ctx, cancel := context.WithTimeout(signalCtx, *deadline)
	defer cancel()

	client := newDiagnosticClient()
	defer client.CloseIdleConnections()

	fmt.Fprintf(
		os.Stderr,
		"Running up to %d samples...\n",
		*samples,
	)

	startedAt := time.Now()
	report := run(
		ctx,
		client,
		target,
		*samples,
		*interval,
		*timeout,
	)

	saved := buildReport(
		target,
		startedAt,
		ReportConfig{
			Samples:    *samples,
			IntervalUS: interval.Microseconds(),
			TimeoutUS:  timeout.Microseconds(),
			DeadlineUS: deadline.Microseconds(),
		},
		report,
	)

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

func compareCLI(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: trace compare <before.json> <after.json>",
		)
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

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			if err := writeVersion(os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			return

		case "family":
			os.Exit(familyCLI(os.Args[2:]))

		case "watch":
			os.Exit(watchCLI(os.Args[2:]))

		case "compare":
			os.Exit(compareCLI(os.Args[2:]))

		case "check":
			os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
		}
	}

	os.Exit(cli())
}
