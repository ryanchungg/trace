package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowRetainsOnlyRecentReports(t *testing.T) {
	window := reportWindow{limit: 2}

	for number := 1; number <= 5; number++ {
		report := exampleReport()
		report.Samples[0].Number = number
		window.add(report)
	}

	if len(window.reports) != 2 {
		t.Fatalf("retained %d reports, want 2", len(window.reports))
	}
	if window.reports[0].Samples[0].Number != 4 ||
		window.reports[1].Samples[0].Number != 5 {
		t.Fatal("window did not retain the two newest reports")
	}
}

func TestNextCycleSkipsMissedStarts(t *testing.T) {
	start := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	next, skipped := nextCycle(
		start,
		start.Add(12*time.Second),
		5*time.Second,
	)

	if !next.Equal(start.Add(15 * time.Second)) {
		t.Fatalf("next = %s, want start + 15s", next)
	}
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2", skipped)
	}
}

func TestNextCycleKeepsFutureStart(t *testing.T) {
	start := time.Now()

	next, skipped := nextCycle(
		start,
		start.Add(time.Second),
		5*time.Second,
	)

	if !next.Equal(start.Add(5*time.Second)) || skipped != 0 {
		t.Fatalf("unexpected schedule: next=%s skipped=%d", next, skipped)
	}
}

func TestRecorderHonorsLimitAndWritesValidJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watch.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	report := exampleReport()
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}

	recorder := reportRecorder{
		file:     file,
		maxBytes: int64(len(encoded) + 1),
	}

	if err := recorder.append(report); err != nil {
		t.Fatal(err)
	}

	if err := recorder.append(report); err == nil {
		t.Fatal("expected recording limit error")
	}

	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(file)
	lines := 0
	for scanner.Scan() {
		if !json.Valid(scanner.Bytes()) {
			t.Fatal("recording contains invalid JSON")
		}
		lines++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if lines != 1 {
		t.Fatalf("lines = %d, want 1", lines)
	}
}
