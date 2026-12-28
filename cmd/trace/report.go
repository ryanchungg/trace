package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"
)

const reportSchemaVersion = 2
const maxReportSize = 2 * 1024 * 1024

type ReportConfig struct {
	Samples    int   `json:"samples"`
	IntervalUS int64 `json:"interval_us"`
	TimeoutUS  int64 `json:"timeout_us"`
	DeadlineUS int64 `json:"deadline_us"`
}

type SavedSample struct {
	Number     int           `json:"number"`
	Outcome    string        `json:"outcome"`
	StatusCode int           `json:"status_code,omitempty"`
	BytesRead  int64         `json:"bytes_read"`
	ElapsedUS  int64         `json:"elapsed_us"`
	ErrorKind  string        `json:"error_kind,omitempty"`
	Trace      *RequestTrace `json:"trace,omitempty"`
}

type Finding struct {
	RuleID   string `json:"rule_id"`
	Message  string `json:"message"`
	Evidence []int  `json:"sample_numbers"`
	NextStep string `json:"next_step"`
}

type Summary struct {
	Requested    int    `json:"requested"`
	Started      int    `json:"started"`
	Successful   int    `json:"successful"`
	Failed       int    `json:"failed"`
	Canceled     int    `json:"canceled"`
	NeverStarted int    `json:"never_started"`
	MedianUS     *int64 `json:"successful_median_us"`
	MinimumUS    *int64 `json:"successful_minimum_us"`
	MaximumUS    *int64 `json:"successful_maximum_us"`
}

type SavedReport struct {
	SchemaVersion int           `json:"schema_version"`
	StartedAt     time.Time     `json:"started_at"`
	Platform      string        `json:"platform"`
	GoVersion     string        `json:"go_version"`
	Target        string        `json:"target"`
	TargetID      string        `json:"target_id"`
	Config        ReportConfig  `json:"config"`
	StopReason    string        `json:"stop_reason"`
	Samples       []SavedSample `json:"samples"`
	Summary       Summary       `json:"summary"`
	Findings      []Finding     `json:"findings"`
}

// Display the URL without query values, credentials, or fragment.
// The path and hostname remain visible.
func sanitizedTarget(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return "[invalid URL]"
	}

	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""

	return u.String()
}

// Compare the actual target without storing its complete URL.
// This fingerprint is an identifier, not encryption or anonymization.
func targetID(target string) string {
	sum := sha256.Sum256([]byte(target))
	return hex.EncodeToString(sum[:])
}

func buildReport(
	target string,
	startedAt time.Time,
	config ReportConfig,
	run Run,
) SavedReport {
	report := SavedReport{
		SchemaVersion: reportSchemaVersion,
		StartedAt:     startedAt.UTC(),
		Platform:      runtime.GOOS + "/" + runtime.GOARCH,
		GoVersion:     runtime.Version(),
		Target:        sanitizedTarget(target),
		TargetID:      targetID(target),
		Config:        config,
		StopReason:    "complete",
		Samples:       make([]SavedSample, 0, len(run.Samples)),
		Findings:      make([]Finding, 0),
	}

	switch {
	case errors.Is(run.StopErr, context.Canceled):
		report.StopReason = "interrupted"
	case errors.Is(run.StopErr, context.DeadlineExceeded):
		report.StopReason = "deadline"
	case run.StopErr != nil:
		report.StopReason = "unknown"
	}

	for index, sample := range run.Samples {
		saved := SavedSample{
			Number:     sample.Number,
			Outcome:    "successful",
			StatusCode: sample.Result.StatusCode,
			BytesRead:  sample.Result.BytesRead,
			ElapsedUS:  sample.Result.Elapsed.Microseconds(),
			Trace:      sample.Result.Trace,
		}

		if sample.Err != nil {
			saved.Outcome = "failed"
			saved.ErrorKind = "request_error"
			if sample.Result.Trace != nil &&
				sample.Result.Trace.ErrorKind != "" {
				saved.ErrorKind = sample.Result.Trace.ErrorKind
			}

			if errors.Is(sample.Err, context.DeadlineExceeded) {
				saved.ErrorKind = "timeout"
			}

			// M2 runs serially, so only its final sample can be
			// interrupted by cancellation of the entire run.
			if run.Canceled > 0 && index == len(run.Samples)-1 {
				saved.Outcome = "canceled"
				saved.ErrorKind = report.StopReason
			}
		}

		// Do not persist sample.Err.Error(): it can contain the full URL.
		report.Samples = append(report.Samples, saved)
	}

	report.Summary = summarize(run.Requested, report.Samples)
	report.Findings = analyze(report.Samples)
	return report
}

func summarize(requested int, samples []SavedSample) Summary {
	summary := Summary{
		Requested:    requested,
		Started:      len(samples),
		NeverStarted: requested - len(samples),
	}

	var latencies []int64

	for _, sample := range samples {
		switch sample.Outcome {
		case "successful":
			summary.Successful++
			latencies = append(latencies, sample.ElapsedUS)
		case "failed":
			summary.Failed++
		case "canceled":
			summary.Canceled++
		}
	}

	if len(latencies) == 0 {
		return summary
	}

	sort.Slice(latencies, func(i, j int) bool {
		return latencies[i] < latencies[j]
	})

	minimum := latencies[0]
	maximum := latencies[len(latencies)-1]
	middle := len(latencies) / 2
	median := latencies[middle]

	if len(latencies)%2 == 0 {
		lower := latencies[middle-1]
		median = lower + (median-lower)/2
	}

	summary.MinimumUS = &minimum
	summary.MaximumUS = &maximum
	summary.MedianUS = &median
	return summary
}

// These rules use only evidence available before M1.
// They deliberately avoid guessing which network layer failed.
func analyze(samples []SavedSample) []Finding {
	findings := make([]Finding, 0)
	var failed, successful, httpErrors, timeouts []int

	for _, sample := range samples {
		switch sample.Outcome {
		case "successful":
			successful = append(successful, sample.Number)
			if sample.StatusCode >= 400 {
				httpErrors = append(httpErrors, sample.Number)
			}
		case "failed":
			failed = append(failed, sample.Number)
			if sample.ErrorKind == "timeout" {
				timeouts = append(timeouts, sample.Number)
			}
		}
	}

	if len(timeouts) > 0 {
		findings = append(findings, Finding{
			RuleID:   "request_timeouts_v1",
			Message:  "Some requests exceeded their deadline. The failure stage is not identified yet.",
			Evidence: timeouts,
			NextStep: "Repeat the check. Detailed stage tracing in M1 will help locate the delay.",
		})
	}

	if len(successful)+len(failed) >= 5 &&
		len(successful) > 0 && len(failed) > 0 {
		findings = append(findings, Finding{
			RuleID:   "mixed_outcomes_v1",
			Message:  "Both successful and failed requests were observed. This is not a packet-loss measurement.",
			Evidence: append(append([]int{}, successful...), failed...),
			NextStep: "Repeat the same check to see whether the mixed outcomes persist.",
		})
	}

	if len(httpErrors) > 0 {
		findings = append(findings, Finding{
			RuleID:   "http_error_responses_v1",
			Message:  "HTTP error responses were received. These are distinct from connection failures.",
			Evidence: httpErrors,
			NextStep: "Inspect the returned status codes and the endpoint's expected behavior.",
		})
	}

	return findings
}

func writeReport(w io.Writer, report SavedReport, format string) error {
	if format == "json" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}

	var output []byte

	appendLine := func(format string, args ...any) {
		output = fmt.Appendf(output, format+"\n", args...)
	}

	appendLine("Target: %s", report.Target)

	for _, sample := range report.Samples {
		elapsed := time.Duration(sample.ElapsedUS) * time.Microsecond

		if sample.Outcome == "successful" {
			appendLine(
				"Sample %d: HTTP %d, %s, %d bytes read",
				sample.Number,
				sample.StatusCode,
				elapsed,
				sample.BytesRead,
			)
		} else {
			appendLine(
				"Sample %d: %s after %s (%s)",
				sample.Number,
				sample.Outcome,
				elapsed,
				sample.ErrorKind,
			)
		}

		if sample.Trace == nil {
			continue
		}
		if sample.Trace.ProxyKnown {
			appendLine("  HTTP proxy configured: %t", sample.Trace.ProxyUsed)
		} else {
			appendLine("  HTTP proxy configuration: unknown")
		}

		if sample.Trace.ErrorKind != "" {
			appendLine(
				"  Failure stage: %s; category: %s",
				sample.Trace.ErrorStage,
				sample.Trace.ErrorKind,
			)
		}

		if sample.Trace.Peer != "" {
			appendLine(
				"  Peer: %s; connection reused: %t",
				sample.Trace.Peer,
				sample.Trace.Reused,
			)
		}

		if sample.Trace.Protocol != "" {
			appendLine("  Protocol: %s", sample.Trace.Protocol)
		}

		for _, phase := range sample.Trace.Phases {
			duration := "n/a"

			if phase.DurationUS != nil {
				duration = (time.Duration(*phase.DurationUS) *
					time.Microsecond).String()
			}

			if phase.Detail == "" {
				appendLine(
					"  %-14s %-11s %s",
					phase.Name,
					phase.State,
					duration,
				)
			} else {
				appendLine(
					"  %-14s %-11s %s (%s)",
					phase.Name,
					phase.State,
					duration,
					phase.Detail,
				)
			}
		}
	}

	s := report.Summary

	appendLine("\nSummary")
	appendLine(
		"Requested: %d; started: %d; never started: %d",
		s.Requested,
		s.Started,
		s.NeverStarted,
	)
	appendLine(
		"Successful: %d; failed: %d; canceled: %d",
		s.Successful,
		s.Failed,
		s.Canceled,
	)

	if s.MedianUS != nil {
		appendLine(
			"Successful-sample latency (n=%d): median %s, range %s to %s",
			s.Successful,
			time.Duration(*s.MedianUS)*time.Microsecond,
			time.Duration(*s.MinimumUS)*time.Microsecond,
			time.Duration(*s.MaximumUS)*time.Microsecond,
		)
	}

	appendLine("Run state: %s", report.StopReason)

	if len(report.Findings) == 0 {
		appendLine(
			"\nNo diagnostic rule matched. " +
				"This does not prove the connection is healthy.",
		)
	}

	for _, finding := range report.Findings {
		appendLine("\nFinding: %s", finding.Message)
		appendLine("Evidence: samples %v", finding.Evidence)
		appendLine("Next: %s", finding.NextStep)
	}

	_, err := w.Write(output)
	return err
}

// Publish a fully written file without overwriting an existing destination.
// Hard-link publication is intended for ordinary local macOS/Linux filesystems.
func saveReport(path string, report SavedReport) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	temp, err := os.CreateTemp(filepath.Dir(path), ".trace-report-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())

	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}

	// os.Link fails if path already exists. No check-then-overwrite race.
	if err := os.Link(temp.Name(), path); err != nil {
		return fmt.Errorf("publish report without overwriting: %w", err)
	}

	return nil
}

func loadReport(path string) (SavedReport, error) {
	var report SavedReport

	file, err := os.Open(path)
	if err != nil {
		return report, err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxReportSize+1))
	if err != nil {
		return report, err
	}
	if len(data) > maxReportSize {
		return report, fmt.Errorf("report exceeds %d bytes", maxReportSize)
	}

	if err := json.Unmarshal(data, &report); err != nil {
		return report, fmt.Errorf("invalid report JSON: %w", err)
	}

	if report.SchemaVersion != reportSchemaVersion {
		return report, fmt.Errorf("unsupported schema version: %d",
			report.SchemaVersion)
	}
	if report.Config.Samples < 1 || report.Config.Samples > 100 ||
		len(report.Samples) > report.Config.Samples {
		return report, errors.New("invalid sample counts")
	}
	if report.TargetID == "" || report.Target == "" ||
		report.Config.TimeoutUS <= 0 ||
		report.Config.DeadlineUS <= 0 ||
		report.Config.IntervalUS < 0 {
		return report, errors.New("invalid report configuration")
	}

	for index, sample := range report.Samples {
		if sample.Number != index+1 ||
			sample.ElapsedUS < 0 || sample.BytesRead < 0 {
			return report, errors.New("invalid sample record")
		}
		switch sample.Outcome {
		case "successful":
			if sample.StatusCode < 100 || sample.StatusCode > 599 {
				return report, errors.New("invalid HTTP status")
			}
		case "failed", "canceled":
		default:
			return report, errors.New("invalid sample outcome")
		}
	}

	// Recalculate derived data instead of trusting edited summary fields.
	report.Summary = summarize(report.Config.Samples, report.Samples)
	report.Findings = analyze(report.Samples)
	return report, nil
}

func compareReports(w io.Writer, before, after SavedReport) error {
	if before.TargetID != after.TargetID {
		return errors.New("targets differ; repeat using the exact same URL")
	}
	if before.Config != after.Config {
		return errors.New("settings differ; use matching sample, timeout, interval, and deadline settings")
	}
	if before.Platform != after.Platform || before.GoVersion != after.GoVersion {
		return errors.New("platform or Go version differs; use equivalent environments")
	}

	fmt.Fprintf(w, "Target: %s\n", before.Target)
	fmt.Fprintf(w, "Successful requests: %d/%d -> %d/%d\n",
		before.Summary.Successful, before.Summary.Started,
		after.Summary.Successful, after.Summary.Started)
	fmt.Fprintf(w, "Run states: %s -> %s\n",
		before.StopReason, after.StopReason)

	if before.Summary.MedianUS == nil || after.Summary.MedianUS == nil {
		_, err := fmt.Fprintln(w,
			"Median comparison unavailable: one run has no successful samples.")
		return err
	}

	oldMedian := *before.Summary.MedianUS
	newMedian := *after.Summary.MedianUS

	fmt.Fprintf(w, "Successful-sample median: %s -> %s\n",
		time.Duration(oldMedian)*time.Microsecond,
		time.Duration(newMedian)*time.Microsecond)

	_, err := fmt.Fprintln(w,
		"Observed differences do not establish a cause. "+
			"Latency excludes failed and canceled samples.")
	return err
}
