package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"time"
)

type FamilyResult struct {
	Family string      `json:"family"`
	Report SavedReport `json:"report"`
}

type FamilyComparison struct {
	Kind      string         `json:"kind"`
	StartedAt time.Time      `json:"started_at"`
	Order     string         `json:"order"`
	Results   []FamilyResult `json:"results"`
	Findings  []string       `json:"findings"`
}

func newFamilyClient(family string) (*http.Client, error) {
	var network string

	switch family {
	case "ipv4":
		network = "tcp4"
	case "ipv6":
		network = "tcp6"
	default:
		return nil, fmt.Errorf("unsupported address family: %s", family)
	}

	client := newDiagnosticClient()
	transport := client.Transport.(*http.Transport)

	dialer := &net.Dialer{}

	transport.DialContext = func(
		ctx context.Context,
		_ string,
		address string,
	) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	}

	return client, nil
}

// Alternate which family goes first in each paired round.
func runFamilyExperiment(
	ctx context.Context,
	clients [2]*http.Client,
	target string,
	samples int,
	interval time.Duration,
	timeout time.Duration,
) [2]Run {
	results := [2]Run{
		{Requested: samples},
		{Requested: samples},
	}

experiment:
	for round := 0; round < samples; round++ {
		if ctx.Err() != nil {
			break
		}

		if round > 0 {
			timer := time.NewTimer(interval)

			select {
			case <-ctx.Done():
				timer.Stop()
				break experiment
			case <-timer.C:
			}
		}

		order := [2]int{0, 1}
		if round%2 == 1 {
			order = [2]int{1, 0}
		}

		for _, index := range order {
			if ctx.Err() != nil {
				break experiment
			}

			single := run(
				ctx,
				clients[index],
				target,
				1,
				0,
				timeout,
			)

			for _, sample := range single.Samples {
				sample.Number = len(results[index].Samples) + 1
				results[index].Samples = append(
					results[index].Samples,
					sample,
				)
			}

			results[index].Canceled += single.Canceled

			if single.StopErr != nil {
				results[index].StopErr = single.StopErr
			}
		}
	}

	if err := ctx.Err(); err != nil {
		for index := range results {
			if len(results[index].Samples) < samples ||
				results[index].Canceled > 0 {
				results[index].StopErr = err
			}
		}
	}

	return results
}

func familyFindings(results []FamilyResult) []string {
	findings := make([]string, 0)

	if len(results) != 2 {
		return findings
	}

	first := results[0]
	second := results[1]

	if first.Report.Summary.Successful > 0 &&
		second.Report.Summary.Started > 0 &&
		second.Report.Summary.Successful == 0 {
		findings = append(findings, fmt.Sprintf(
			"%s succeeded, but none of the started %s requests succeeded. "+
				"Inspect the failed phases; this does not establish the responsible component.",
			first.Family,
			second.Family,
		))
	}

	if second.Report.Summary.Successful > 0 &&
		first.Report.Summary.Started > 0 &&
		first.Report.Summary.Successful == 0 {
		findings = append(findings, fmt.Sprintf(
			"%s succeeded, but none of the started %s requests succeeded. "+
				"Inspect the failed phases; this does not establish the responsible component.",
			second.Family,
			first.Family,
		))
	}

	return findings
}

func writeFamilyComparison(
	w io.Writer,
	comparison FamilyComparison,
	format string,
) error {
	if format == "json" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(comparison)
	}

	for _, result := range comparison.Results {
		if _, err := fmt.Fprintf(
			w,
			"\n=== %s ===\n",
			result.Family,
		); err != nil {
			return err
		}

		if err := writeReport(w, result.Report, "text"); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(
		w,
		"\nAddress-family comparison",
	); err != nil {
		return err
	}

	for _, result := range comparison.Results {
		summary := result.Report.Summary

		median := "unavailable"
		if summary.MedianUS != nil {
			median = (time.Duration(*summary.MedianUS) *
				time.Microsecond).String()
		}

		if _, err := fmt.Fprintf(
			w,
			"%s: %d/%d started requests succeeded; median %s\n",
			result.Family,
			summary.Successful,
			summary.Started,
			median,
		); err != nil {
			return err
		}
	}

	for _, finding := range comparison.Findings {
		if _, err := fmt.Fprintln(
			w,
			"\nFinding:",
			finding,
		); err != nil {
			return err
		}
	}

	_, err := fmt.Fprintln(
		w,
		"\nMedians exclude failed requests. "+
			"Results may involve different server addresses and routes.\n"+
			"A family with no successful requests is not automatically broken: "+
			"DNS records, local connectivity, routing, or the service may differ.",
	)

	return err
}

func familyCLI(args []string) int {
	flags := flag.NewFlagSet("family", flag.ContinueOnError)

	samples := flags.Int(
		"samples", 3,
		"requests per address family (1–100)",
	)
	timeout := flags.Duration(
		"timeout", 5*time.Second,
		"maximum duration of each request",
	)
	deadline := flags.Duration(
		"deadline", 30*time.Second,
		"maximum duration of the whole experiment",
	)
	interval := flags.Duration(
		"interval", 250*time.Millisecond,
		"pause between paired rounds",
	)
	format := flags.String(
		"format", "text",
		"output format: text or json",
	)

	if err := flags.Parse(args); err != nil {
		return 2
	}

	if flags.NArg() != 1 ||
		*samples < 1 || *samples > 100 ||
		*timeout <= 0 || *deadline <= 0 || *interval < 0 ||
		(*format != "text" && *format != "json") {
		fmt.Fprintln(
			os.Stderr,
			"Usage: trace family [flags] <HTTP/HTTPS hostname URL>",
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

	if net.ParseIP(parsed.Hostname()) != nil {
		fmt.Fprintln(
			os.Stderr,
			"Family comparison requires a hostname, not a literal IP address.",
		)
		return 2
	}

	ipv4, err := newFamilyClient("ipv4")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer ipv4.CloseIdleConnections()

	ipv6, err := newFamilyClient("ipv6")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer ipv6.CloseIdleConnections()

	known, used := proxyConfiguration(ipv4, target)
	if !known || used {
		fmt.Fprintln(
			os.Stderr,
			"Family comparison requires a known direct connection. "+
				"An applicable HTTP proxy is configured or its configuration is unknown.",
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

	startedAt := time.Now()

	fmt.Fprintf(
		os.Stderr,
		"Comparing IPv4 and IPv6: up to %d requests each.\n",
		*samples,
	)

	runs := runFamilyExperiment(
		ctx,
		[2]*http.Client{ipv4, ipv6},
		target,
		*samples,
		*interval,
		*timeout,
	)

	config := ReportConfig{
		Samples:    *samples,
		IntervalUS: interval.Microseconds(),
		TimeoutUS:  timeout.Microseconds(),
		DeadlineUS: deadline.Microseconds(),
	}

	comparison := FamilyComparison{
		Kind:      "address_family_comparison",
		StartedAt: startedAt.UTC(),
		Order:     "ipv4-first on odd rounds; ipv6-first on even rounds",
		Results: []FamilyResult{
			{
				Family: "ipv4",
				Report: buildReport(
					target,
					startedAt,
					config,
					runs[0],
				),
			},
			{
				Family: "ipv6",
				Report: buildReport(
					target,
					startedAt,
					config,
					runs[1],
				),
			},
		},
	}

	comparison.Findings = familyFindings(comparison.Results)

	if err := writeFamilyComparison(
		os.Stdout,
		comparison,
		*format,
	); err != nil {
		fmt.Fprintln(os.Stderr, "Write comparison:", err)
		return 2
	}

	if signalCtx.Err() != nil {
		return 130
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 1
	}

	for _, result := range comparison.Results {
		if result.Report.Summary.Successful != *samples {
			return 1
		}
	}

	return 0
}
