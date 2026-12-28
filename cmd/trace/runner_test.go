package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunRepeatedSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	report := run(ctx, server.Client(), server.URL, 3, 0, time.Second)

	if len(report.Samples) != 3 {
		t.Fatalf("started = %d, want 3", len(report.Samples))
	}
	if report.StopErr != nil {
		t.Fatalf("unexpected stop: %v", report.StopErr)
	}
	for _, sample := range report.Samples {
		if sample.Err != nil {
			t.Fatalf("sample %d failed: %v", sample.Number, sample.Err)
		}
	}
}

func TestRunContinuesAfterProbeTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
	))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	report := run(
		ctx, server.Client(), server.URL,
		2, 0, 50*time.Millisecond,
	)

	if len(report.Samples) != 2 {
		t.Fatalf("started = %d, want 2", len(report.Samples))
	}
	if report.StopErr != nil {
		t.Fatalf("whole run unexpectedly stopped: %v", report.StopErr)
	}
	if report.Canceled != 0 {
		t.Fatalf("canceled = %d, want 0", report.Canceled)
	}
	for _, sample := range report.Samples {
		if sample.Err == nil {
			t.Fatalf("sample %d should have timed out", sample.Number)
		}
	}
}

func TestRunCancellationPreservesPartialReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			cancel()
			<-r.Context().Done()
		},
	))
	defer server.Close()

	report := run(ctx, server.Client(), server.URL, 5, 0, time.Second)

	if len(report.Samples) != 1 {
		t.Fatalf("started = %d, want 1", len(report.Samples))
	}
	if report.Canceled != 1 {
		t.Fatalf("canceled = %d, want 1", report.Canceled)
	}
	if report.StopErr != context.Canceled {
		t.Fatalf("stop = %v, want context canceled", report.StopErr)
	}
}

func TestMedian(t *testing.T) {
	values := []time.Duration{
		40 * time.Millisecond,
		10 * time.Millisecond,
		30 * time.Millisecond,
		20 * time.Millisecond,
	}

	if got := median(values); got != 25*time.Millisecond {
		t.Errorf("median = %s, want 25ms", got)
	}
	if values[0] != 40*time.Millisecond {
		t.Error("median modified the original slice")
	}
}
