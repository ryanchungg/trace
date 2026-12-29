package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRepeatedCancellationReleasesHandlers(t *testing.T) {
	entered := make(chan struct{}, 1)
	exited := make(chan struct{}, 1)

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-r.Context().Done()
			exited <- struct{}{}
		},
	))
	defer server.Close()

	client := newDiagnosticClient()
	defer client.CloseIdleConnections()

	client.Transport.(*http.Transport).Proxy = nil

	for iteration := 0; iteration < 20; iteration++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)

		go func() {
			_, err := probe(ctx, client, server.URL)
			done <- err
		}()

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("request did not reach the server")
		}

		cancel()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected cancellation error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("probe did not stop after cancellation")
		}

		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			t.Fatal("server handler remained active after cancellation")
		}
	}
}
