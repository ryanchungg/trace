package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"syscall"
)

// Use the same transport policy for check and watch.
func newDiagnosticClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()

	transport.DisableKeepAlives = true
	transport.ForceAttemptHTTP2 = false

	transport.TLSNextProto = map[string]func(
		string,
		*tls.Conn,
	) http.RoundTripper{}

	// Advertise only HTTP/1.1 during TLS protocol negotiation.
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	} else {
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
	}

	transport.TLSClientConfig.NextProtos = []string{"http/1.1"}

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(
			req *http.Request,
			via []*http.Request,
		) error {
			return http.ErrUseLastResponse
		},
	}
}

// Determine the proxy configuration applicable to this request.
// This detects configured HTTP proxies, not VPN routing.
func proxyConfiguration(
	client *http.Client,
	target string,
) (known bool, used bool) {
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}

	httpTransport, ok := transport.(*http.Transport)
	if !ok {
		return false, false
	}

	if httpTransport.Proxy == nil {
		return true, false
	}

	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return false, false
	}

	proxyURL, err := httpTransport.Proxy(req)
	if err != nil {
		return false, false
	}

	return true, proxyURL != nil
}

func failureDetails(
	trace *RequestTrace,
	err error,
) (stage string, kind string) {
	if err == nil {
		return "", ""
	}

	stage = "unknown"
	kind = "request_error"

	// Explicit body-read observations identify this stage reliably.
	if trace != nil {
		for _, phase := range trace.Phases {
			if phase.Name == "body" && phase.State == "failed" {
				stage = "body"
				kind = "body_read"
			}
		}
	}

	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		stage = "dns"
		kind = "dns_failure"

		if dnsError.IsNotFound {
			kind = "dns_not_found"
		}
	}

	var certificateError *tls.CertificateVerificationError
	if errors.As(err, &certificateError) {
		stage = "tls"
		kind = "tls_verification"
	}

	var operationError *net.OpError
	if stage == "unknown" &&
		errors.As(err, &operationError) &&
		operationError.Op == "dial" {
		stage = "tcp"
		kind = "connection_error"
	}

	if errors.Is(err, syscall.ECONNREFUSED) {
		kind = "connection_refused"
	}

	// A timeout does not, by itself, identify the responsible stage.
	var networkError net.Error

	switch {
	case errors.Is(err, context.Canceled):
		kind = "canceled"

	case errors.Is(err, context.DeadlineExceeded):
		kind = "timeout"

	case errors.As(err, &networkError) && networkError.Timeout():
		kind = "timeout"
	}

	return stage, kind
}

func annotateTrace(
	trace *RequestTrace,
	client *http.Client,
	target string,
	err error,
) {
	if trace == nil {
		return
	}

	trace.ProxyKnown, trace.ProxyUsed = proxyConfiguration(client, target)
	trace.ErrorStage, trace.ErrorKind = failureDetails(trace, err)

	parsed, parseErr := url.Parse(target)
	if parseErr != nil {
		return
	}

	for index := range trace.Phases {
		phase := &trace.Phases[index]

		// Do not change an actual observation or unfinished phase.
		// Empty detail distinguishes a completely absent callback pair.
		if phase.State != "unavailable" ||
			phase.DurationUS != nil ||
			phase.Detail != "" {
			continue
		}

		switch {
		case phase.Name == "dns" &&
			trace.ProxyKnown &&
			!trace.ProxyUsed &&
			net.ParseIP(parsed.Hostname()) != nil:
			phase.State = "skipped"
			phase.Detail = "direct IP-address target"

		case phase.Name == "tls" &&
			trace.ProxyKnown &&
			!trace.ProxyUsed &&
			parsed.Scheme == "http":
			phase.State = "skipped"
			phase.Detail = "plain HTTP request"
		}
	}
}
