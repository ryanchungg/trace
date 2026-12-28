package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFamilyIPv4PreservesHostname(t *testing.T) {
	receivedHost := make(chan string, 1)

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			receivedHost <- r.Host
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	target := "http://localhost:" + port

	client, err := newFamilyClient("ipv4")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	// Keep local tests independent of proxy environment settings.
	client.Transport.(*http.Transport).Proxy = nil

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, err := probe(ctx, client, target)
	if err != nil {
		t.Fatal(err)
	}

	if got := <-receivedHost; got != "localhost:"+port {
		t.Fatalf("Host = %s, want localhost:%s", got, port)
	}

	host, _, err := net.SplitHostPort(result.Trace.Peer)
	if err != nil {
		t.Fatal(err)
	}

	if net.ParseIP(host).To4() == nil {
		t.Fatalf("peer is not IPv4: %s", result.Trace.Peer)
	}
}

func TestFamilyIPv6Connection(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}

	server := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))

	// Replace the fixture's default listener with an IPv6-only listener.
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()

	client, err := newFamilyClient("ipv6")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	client.Transport.(*http.Transport).Proxy = nil

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, err := probe(ctx, client, server.URL)
	if err != nil {
		t.Fatal(err)
	}

	host, _, err := net.SplitHostPort(result.Trace.Peer)
	if err != nil {
		t.Fatal(err)
	}

	ip := net.ParseIP(host)
	if ip == nil || ip.To4() != nil {
		t.Fatalf("peer is not IPv6: %s", result.Trace.Peer)
	}
}

func TestFamilyClientKeepsCertificateVerification(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "hello")
		},
	))
	defer server.Close()

	client, err := newFamilyClient("ipv4")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	client.Transport.(*http.Transport).Proxy = nil

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, err := probe(ctx, client, server.URL)
	if err == nil {
		t.Fatal("expected certificate verification failure")
	}

	if result.Trace.ErrorKind != "tls_verification" {
		t.Fatalf(
			"error category = %s, want tls_verification",
			result.Trace.ErrorKind,
		)
	}
}

func TestCanceledFamilyExperimentStartsNoRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results := runFamilyExperiment(
		ctx,
		[2]*http.Client{},
		"http://localhost",
		3,
		0,
		time.Second,
	)

	for index, result := range results {
		if len(result.Samples) != 0 {
			t.Fatalf("family %d unexpectedly started requests", index)
		}
		if result.StopErr != context.Canceled {
			t.Fatalf("family %d did not preserve cancellation", index)
		}
	}
}

func TestFamilyRejectsUnknownMode(t *testing.T) {
	_, err := newFamilyClient("invalid")

	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatal("expected unsupported-family error")
	}
}
