package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"time"
)

// Keep only a fixed number of recent cycles in memory.
type reportWindow struct {
	limit   int
	reports []SavedReport
}

func (w *reportWindow) add(report SavedReport) {
	if len(w.reports) < w.limit {
		w.reports = append(w.reports, report)
		return
	}

	copy(w.reports, w.reports[1:])
	w.reports[len(w.reports)-1] = report
}

// Skip missed scheduling opportunities instead of creating a backlog.
func nextCycle(
	scheduled time.Time,
	finished time.Time,
	interval time.Duration,
) (time.Time, int) {
	next := scheduled.Add(interval)
	skipped := 0

	if !next.After(finished) {
		skipped = int(finished.Sub(next)/interval) + 1
		next = next.Add(time.Duration(skipped) * interval)
	}

	return next, skipped
}

type reportRecorder struct {
	file     *os.File
	written  int64
	maxBytes int64
}

func (r *reportRecorder) append(report SavedReport) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	if int64(len(data)) > r.maxBytes-r.written {
		return fmt.Errorf(
			"recording limit reached: maximum %d bytes",
			r.maxBytes,
		)
	}

	start := r.written

	n, err := r.file.Write(data)
	if err != nil || n != len(data) {
		rollbackErr := r.file.Truncate(start)
		if rollbackErr != nil {
			return fmt.Errorf(
				"recording write failed and rollback failed: %v",
				rollbackErr,
			)
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("incomplete recording write")
	}

	r.written += int64(n)
	return nil
}

func printWatchSummary(
	window reportWindow,
	cycles int,
	skipped int,
) {
	var successful, failed, canceled int

	for _, report := range window.reports {
		successful += report.Summary.Successful
		failed += report.Summary.Failed
		canceled += report.Summary.Canceled
	}

	fmt.Println("\nWatch summary")
	fmt.Printf("Cycles observed: %d\n", cycles)
	fmt.Printf("Scheduled opportunities skipped: %d\n", skipped)
	fmt.Printf("Recent cycles retained: %d\n", len(window.reports))
	fmt.Printf(
		"Requests in retained window: %d successful, %d failed, %d canceled\n",
		successful, failed, canceled,
	)
	fmt.Println(
		"Counts above cover the retained window, not necessarily the whole session.",
	)
}

func watchCLI(args []string) int {
	flags := flag.NewFlagSet("watch", flag.ContinueOnError)

	interval := flags.Duration(
		"interval", 30*time.Second,
		"time between scheduled cycle starts",
	)
	duration := flags.Duration(
		"duration", 10*time.Minute,
		"maximum watch duration",
	)
	samples := flags.Int(
		"samples", 1,
		"requests per cycle (1–100)",
	)
	timeout := flags.Duration(
		"timeout", 5*time.Second,
		"maximum duration of one request",
	)
	deadline := flags.Duration(
		"deadline", 30*time.Second,
		"maximum duration of one cycle",
	)
	windowSize := flags.Int(
		"window", 20,
		"recent cycles retained in memory (1–100)",
	)
	recordPath := flags.String(
		"record", "",
		"optional new JSONL recording file",
	)
	maxBytes := flags.Int64(
		"max-bytes", 10*1024*1024,
		"maximum recording size",
	)

	if err := flags.Parse(args); err != nil {
		return 2
	}

	if flags.NArg() != 1 ||
		*interval <= 0 || *duration <= 0 ||
		*timeout <= 0 || *deadline <= 0 ||
		*samples < 1 || *samples > 100 ||
		*windowSize < 1 || *windowSize > 100 ||
		*maxBytes <= 0 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: trace watch [flags] <http:// or https:// URL>",
		)
		return 2
	}

	target := flags.Arg(0)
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

	var recorder *reportRecorder

	if *recordPath != "" {
		file, err := os.OpenFile(
			*recordPath,
			os.O_WRONLY|os.O_CREATE|os.O_EXCL,
			0600,
		)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Create recording:", err)
			return 2
		}

		recorder = &reportRecorder{
			file:     file,
			maxBytes: *maxBytes,
		}
	}

	signalCtx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
	)
	defer stop()

	ctx, cancel := context.WithTimeout(signalCtx, *duration)
	defer cancel()

	watchDeadline, _ := ctx.Deadline()

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(
			req *http.Request,
			via []*http.Request,
		) error {
			return http.ErrUseLastResponse
		},
	}

	window := reportWindow{limit: *windowSize}
	cycles := 0
	skipped := 0
	exitCode := 0
	scheduled := time.Now()

	fmt.Fprintf(
		os.Stderr,
		"Watching for up to %s; scheduled interval %s. Press Ctrl+C to stop.\n",
		*duration,
		*interval,
	)

watchLoop:
	for {
		// Do not schedule a cycle at or after the watch deadline.
		if !scheduled.Before(watchDeadline) {
			break
		}

		// Wait until the next start, while remaining cancelable.
		if wait := time.Until(scheduled); wait > 0 {
			timer := time.NewTimer(wait)

			select {
			case <-ctx.Done():
				timer.Stop()
				break watchLoop
			case <-timer.C:
			}
		}

		// A timer can wake late, and context cancellation may lag
		// slightly behind the actual deadline.
		if ctx.Err() != nil || !time.Now().Before(watchDeadline) {
			break
		}

		startedAt := time.Now()
		cycleCtx, cycleCancel := context.WithTimeout(ctx, *deadline)

		sampleGap := 250 * time.Millisecond
		result := run(
			cycleCtx,
			client,
			target,
			*samples,
			sampleGap,
			*timeout,
		)
		cycleCancel()

		report := buildReport(
			target,
			startedAt,
			ReportConfig{
				Samples:    *samples,
				IntervalUS: sampleGap.Microseconds(),
				TimeoutUS:  timeout.Microseconds(),
				DeadlineUS: deadline.Microseconds(),
			},
			result,
		)

		cycles++
		window.add(report)

		fmt.Printf(
			"\nCycle %d at %s\n",
			cycles,
			startedAt.Format(time.RFC3339),
		)

		if err := writeReport(os.Stdout, report, "text"); err != nil {
			fmt.Fprintln(os.Stderr, "Write output:", err)
			exitCode = 2
			break
		}

		if recorder != nil {
			if err := recorder.append(report); err != nil {
				fmt.Fprintln(os.Stderr, "Recording stopped:", err)
				exitCode = 2
				break
			}
		}

		if ctx.Err() != nil {
			break
		}

		var missed int
		scheduled, missed = nextCycle(
			scheduled,
			time.Now(),
			*interval,
		)
		skipped += missed
	}

	printWatchSummary(window, cycles, skipped)

	if recorder != nil {
		syncErr := recorder.file.Sync()
		closeErr := recorder.file.Close()

		if syncErr != nil || closeErr != nil {
			fmt.Fprintf(
				os.Stderr,
				"Finalize recording: sync=%v close=%v\n",
				syncErr,
				closeErr,
			)
			return 2
		}

		fmt.Fprintf(
			os.Stderr,
			"Recording saved: %s (%d bytes)\n",
			*recordPath,
			recorder.written,
		)
	}

	if exitCode != 0 {
		return exitCode
	}
	if signalCtx.Err() != nil {
		return 130
	}

	return 0
}
