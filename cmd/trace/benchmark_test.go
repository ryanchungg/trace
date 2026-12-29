package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Includes the local server, networking, tracing, and response reading.
func BenchmarkLocalProbe(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	client := newDiagnosticClient()
	defer client.CloseIdleConnections()

	client.Transport.(*http.Transport).Proxy = nil

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		ctx, cancel := context.WithTimeout(
			context.Background(),
			time.Second,
		)

		result, err := probe(ctx, client, server.URL)
		cancel()

		if err != nil {
			b.Fatal(err)
		}
		if result.StatusCode != http.StatusOK {
			b.Fatalf("unexpected status: %d", result.StatusCode)
		}
	}
}

// Measures recorder overhead without making network requests.
func BenchmarkTraceRecorder(b *testing.B) {
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		recorder := &traceRecorder{}

		recorder.begin("dns", "")
		recorder.end("dns", "", nil)

		recorder.begin("tcp", "tcp4 127.0.0.1:8080")
		recorder.end("tcp", "tcp4 127.0.0.1:8080", nil)

		recorder.begin("response_wait", "")
		recorder.end("response_wait", "", nil)

		snapshot := recorder.snapshot()
		if len(snapshot.Phases) == 0 {
			b.Fatal("missing phases")
		}
	}
}

// Measures serialization separately from network behavior.
func BenchmarkReportJSON(b *testing.B) {
	report := exampleReport()

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		data, err := json.Marshal(report)
		if err != nil {
			b.Fatal(err)
		}
		if len(data) == 0 {
			b.Fatal("empty JSON")
		}
	}
}
