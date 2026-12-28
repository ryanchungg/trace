package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func exampleReport() SavedReport {
	return buildReport(
		"https://example.com/api?token=secret",
		time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
		ReportConfig{
			Samples:    1,
			TimeoutUS:  5_000_000,
			DeadlineUS: 30_000_000,
		},
		Run{
			Requested: 1,
			Samples: []Sample{{
				Number: 1,
				Result: Result{
					StatusCode: 200,
					BytesRead:  5,
					Elapsed:    20 * time.Millisecond,
				},
			}},
		},
	)
}

func TestReportRedactsQuery(t *testing.T) {
	report := exampleReport()

	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(data), "secret") {
		t.Fatal("report contains the original query value")
	}
	if report.Target != "https://example.com/api" {
		t.Fatalf("unexpected target: %s", report.Target)
	}
}

func TestSaveLoadAndNoOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	report := exampleReport()

	if err := saveReport(path, report); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := saveReport(path, report); err == nil {
		t.Fatal("expected existing-file error")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("existing report changed")
	}

	loaded, err := loadReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Summary.Successful != 1 {
		t.Fatal("loaded summary is incorrect")
	}
}

func TestTimeoutFinding(t *testing.T) {
	report := buildReport(
		"https://example.com",
		time.Now(),
		ReportConfig{Samples: 1},
		Run{
			Requested: 1,
			Samples: []Sample{{
				Number: 1,
				Err:    context.DeadlineExceeded,
			}},
		},
	)

	if len(report.Findings) != 1 ||
		report.Findings[0].RuleID != "request_timeouts_v1" {
		t.Fatalf("unexpected findings: %+v", report.Findings)
	}
}

func TestComparisonRejectsDifferentSettings(t *testing.T) {
	before := exampleReport()
	after := exampleReport()
	after.Config.TimeoutUS++

	var output bytes.Buffer
	if err := compareReports(&output, before, after); err == nil {
		t.Fatal("expected incompatible-settings error")
	}
}

func TestJSONOutput(t *testing.T) {
	var output bytes.Buffer

	if err := writeReport(&output, exampleReport(), "json"); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(output.Bytes()) {
		t.Fatal("output is not valid JSON")
	}
}

func TestLoadRejectsUnknownSchema(t *testing.T) {
	report := exampleReport()
	report.SchemaVersion = 999

	path := filepath.Join(t.TempDir(), "report.json")
	if err := saveReport(path, report); err != nil {
		t.Fatal(err)
	}

	if _, err := loadReport(path); err == nil {
		t.Fatal("expected unsupported-schema error")
	}
}

func TestRawRequestErrorsAreNotSaved(t *testing.T) {
	report := buildReport(
		"https://example.com",
		time.Now(),
		ReportConfig{Samples: 1},
		Run{
			Requested: 1,
			Samples: []Sample{{
				Number: 1,
				Err:    errors.New("request failed with password=secret"),
			}},
		},
	)

	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Fatal("raw error leaked into the report")
	}
}
