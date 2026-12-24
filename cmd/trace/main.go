package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

type Result struct {
	StatusCode int
	BytesRead  int64
	Elapsed    time.Duration
}

// probe performs one request. The caller controls its deadline.
func probe(ctx context.Context, client *http.Client, target string) (Result, error) {
	start := time.Now()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Result{}, fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{Elapsed: time.Since(start)}, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	// Read a bounded portion instead of downloading an arbitrary amount.
	// Discard the content because this tool measures the connection.
	bytesRead, err := io.Copy(
		io.Discard,
		io.LimitReader(resp.Body, 64*1024),
	)

	result := Result{
		StatusCode: resp.StatusCode,
		BytesRead:  bytesRead,
		Elapsed:    time.Since(start),
	}

	if err != nil {
		return result, fmt.Errorf("read response: %w", err)
	}

	return result, nil
}

func main() {
	timeout := flag.Duration("timeout", 5*time.Second, "maximum request duration")
	flag.Parse()

	if flag.NArg() != 1 || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "Usage: trace --timeout 5s <url>")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	// Do not follow redirects: measure only the requested endpoint.
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	result, err := probe(ctx, client, flag.Arg(0))

	fmt.Printf("Elapsed: %s\n", result.Elapsed.Round(time.Millisecond))

	if err != nil {
		fmt.Fprintln(os.Stderr, "Request failed:", err)
		os.Exit(1)
	}

	fmt.Printf("HTTP status: %d\n", result.StatusCode)
	fmt.Printf("Response bytes read: %d (maximum 65536)\n", result.BytesRead)
}
