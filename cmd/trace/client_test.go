package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDiagnosticClientPolicy(t *testing.T) {
	client := newDiagnosticClient()
	defer client.CloseIdleConnections()

	transport := client.Transport.(*http.Transport)

	if !transport.DisableKeepAlives {
		t.Fatal("expected fresh connections")
	}
	if transport.ForceAttemptHTTP2 {
		t.Fatal("HTTP/2 should not be forced")
	}
	if transport.TLSNextProto == nil || len(transport.TLSNextProto) != 0 {
		t.Fatal("expected automatic HTTP/2 support to be disabled")
	}

	if err := client.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatal("redirects should not be followed")
	}
}

func TestDirectHTTPHasClearSkipReasons(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	client := newDiagnosticClient()
	defer client.CloseIdleConnections()

	// Make this test independent of the machine's proxy environment.
	client.Transport.(*http.Transport).Proxy = nil

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	result, err := probe(ctx, client, server.URL)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"dns", "tls"} {
		phase := findPhase(result.Trace, name)

		if phase == nil || phase.State != "skipped" || phase.Detail == "" {
			t.Fatalf("%s should have a clear skip reason: %+v", name, phase)
		}
	}

	if result.Trace.Protocol != "HTTP/1.1" {
		t.Fatalf("protocol = %s, want HTTP/1.1", result.Trace.Protocol)
	}
}

func TestFailureDetailsDNS(t *testing.T) {
	err := &net.DNSError{
		Err:        "no such host",
		Name:       "missing.invalid",
		IsNotFound: true,
	}

	stage, kind := failureDetails(nil, err)

	if stage != "dns" || kind != "dns_not_found" {
		t.Fatalf("got stage=%s kind=%s", stage, kind)
	}
}

func TestTimeoutDoesNotInventStage(t *testing.T) {
	stage, kind := failureDetails(nil, context.DeadlineExceeded)

	if stage != "unknown" || kind != "timeout" {
		t.Fatalf("got stage=%s kind=%s", stage, kind)
	}
}

func TestBodyTimeoutKeepsObservedStage(t *testing.T) {
	trace := &RequestTrace{
		Phases: []PhaseTiming{{
			Name:  "body",
			State: "failed",
		}},
	}

	stage, kind := failureDetails(trace, context.DeadlineExceeded)

	if stage != "body" || kind != "timeout" {
		t.Fatalf("got stage=%s kind=%s", stage, kind)
	}
}
