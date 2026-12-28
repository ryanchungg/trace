package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func findPhase(trace *RequestTrace, name string) *PhaseTiming {
	if trace == nil {
		return nil
	}

	for index := range trace.Phases {
		if trace.Phases[index].Name == name {
			return &trace.Phases[index]
		}
	}

	return nil
}

func TestTraceDelayedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			timer := time.NewTimer(100 * time.Millisecond)
			defer timer.Stop()

			select {
			case <-timer.C:
				fmt.Fprint(w, "hello")
			case <-r.Context().Done():
			}
		},
	))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, err := probe(ctx, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}

	wait := findPhase(result.Trace, "response_wait")
	if wait == nil || wait.State != "observed" || wait.DurationUS == nil {
		t.Fatalf("missing response wait: %+v", wait)
	}

	// Allow scheduling tolerance instead of asserting an exact duration.
	if *wait.DurationUS < 80_000 {
		t.Fatalf("response wait = %d us, expected injected delay",
			*wait.DurationUS)
	}
}

func TestTraceStalledBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	))
	defer server.Close()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		300*time.Millisecond,
	)
	defer cancel()

	result, err := probe(ctx, server.Client(), server.URL)
	if err == nil {
		t.Fatal("expected body timeout")
	}

	body := findPhase(result.Trace, "body")
	if body == nil || body.State != "failed" {
		t.Fatalf("expected failed body phase, got %+v", body)
	}

	if result.StatusCode != http.StatusOK {
		t.Fatal("response headers should have arrived before the timeout")
	}
}

func TestTraceTLSVerificationFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	// Use a normal client, not server.Client(), which trusts the fixture.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, err := probe(ctx, client, server.URL)
	if err == nil {
		t.Fatal("expected certificate verification failure")
	}

	tlsPhase := findPhase(result.Trace, "tls")
	if tlsPhase == nil || tlsPhase.State != "failed" {
		t.Fatalf("expected failed TLS phase, got %+v", tlsPhase)
	}
}

func TestTraceMissingPhasesAreNotZero(t *testing.T) {
	recorder := &traceRecorder{}
	snapshot := recorder.snapshot()

	for _, phase := range snapshot.Phases {
		if phase.State != "unavailable" || phase.DurationUS != nil {
			t.Fatalf("invented measurement: %+v", phase)
		}
	}
}

func TestTracePreservesConnectionAttempts(t *testing.T) {
	recorder := &traceRecorder{}

	recorder.begin("tcp", "tcp [::1]:8080")
	recorder.begin("tcp", "tcp 127.0.0.1:8080")

	recorder.end("tcp", "tcp [::1]:8080", fmt.Errorf("connection failed"))
	recorder.end("tcp", "tcp 127.0.0.1:8080", nil)

	snapshot := recorder.snapshot()
	attempts := 0

	for _, phase := range snapshot.Phases {
		if phase.Name == "tcp" {
			attempts++
		}
	}

	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestTraceConcurrentCallbacksAndSnapshot(t *testing.T) {
	recorder := &traceRecorder{}
	var workers sync.WaitGroup

	for i := 0; i < 20; i++ {
		workers.Add(1)

		go func(number int) {
			defer workers.Done()

			detail := fmt.Sprintf("attempt-%d", number)
			recorder.begin("tcp", detail)
			recorder.end("tcp", detail, nil)
		}(i)
	}

	snapshot := recorder.snapshot()
	workers.Wait()

	// Callbacks after freezing must not modify the snapshot.
	before := len(snapshot.Phases)

	recorder.begin("tcp", "late")
	recorder.end("tcp", "late", nil)

	if len(snapshot.Phases) != before {
		t.Fatal("snapshot changed after finalization")
	}
}
