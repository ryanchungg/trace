package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

type PhaseTiming struct {
	Name       string `json:"name"`
	Detail     string `json:"detail,omitempty"`
	State      string `json:"state"`
	DurationUS *int64 `json:"duration_us"`
}

type RequestTrace struct {
	Phases     []PhaseTiming `json:"phases"`
	Peer       string        `json:"peer,omitempty"`
	Reused     bool          `json:"reused"`
	Protocol   string        `json:"protocol,omitempty"`
	ProxyKnown bool          `json:"proxy_known"`
	ProxyUsed  bool          `json:"proxy_used"`
	ErrorStage string        `json:"error_stage,omitempty"`
	ErrorKind  string        `json:"error_kind,omitempty"`
}

type activePhase struct {
	name    string
	detail  string
	started time.Time
	elapsed time.Duration
	ended   bool
	failed  bool
}

type traceRecorder struct {
	mu       sync.Mutex
	frozen   bool
	phases   []activePhase
	peer     string
	reused   bool
	protocol string
}

func (r *traceRecorder) begin(name, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.frozen {
		return
	}

	r.phases = append(r.phases, activePhase{
		name:    name,
		detail:  detail,
		started: time.Now(),
	})
}

func (r *traceRecorder) end(name, detail string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.frozen {
		return
	}

	// Preserve separate attempts instead of overwriting one timestamp.
	// Match the oldest unfinished phase with the same identifiers.
	for i := range r.phases {
		phase := &r.phases[i]

		if phase.name == name &&
			phase.detail == detail &&
			!phase.ended {
			phase.elapsed = time.Since(phase.started)
			phase.ended = true
			phase.failed = err != nil
			return
		}
	}

	// No matching start means there is no reliable duration to record.
}

func (r *traceRecorder) connection(info httptrace.GotConnInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.frozen {
		return
	}

	r.reused = info.Reused

	if info.Conn != nil && info.Conn.RemoteAddr() != nil {
		r.peer = info.Conn.RemoteAddr().String()
	}
}

func (r *traceRecorder) setProtocol(protocol string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.frozen {
		r.protocol = protocol
	}
}

func (r *traceRecorder) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart: func(info httptrace.DNSStartInfo) {
			r.begin("dns", "")
		},
		DNSDone: func(info httptrace.DNSDoneInfo) {
			r.end("dns", "", info.Err)
		},

		ConnectStart: func(network, address string) {
			r.begin("tcp", network+" "+address)
		},
		ConnectDone: func(network, address string, err error) {
			r.end("tcp", network+" "+address, err)
		},

		TLSHandshakeStart: func() {
			r.begin("tls", "")
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			r.end("tls", "", err)
		},

		GotConn: r.connection,

		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				r.begin("response_wait", "")
			}
		},

		GotFirstResponseByte: func() {
			r.end("response_wait", "", nil)
		},
	}
}

func (r *traceRecorder) snapshot() *RequestTrace {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Later callbacks safely stop updating this recorder.
	r.frozen = true

	result := &RequestTrace{
		Phases:   make([]PhaseTiming, 0, len(r.phases)+5),
		Peer:     r.peer,
		Reused:   r.reused,
		Protocol: r.protocol,
	}

	seen := make(map[string]bool)

	for _, phase := range r.phases {
		timing := PhaseTiming{
			Name:   phase.name,
			Detail: phase.detail,
			State:  "unavailable",
		}

		if phase.ended {
			duration := phase.elapsed.Microseconds()
			timing.DurationUS = &duration
			timing.State = "observed"

			if phase.failed {
				timing.State = "failed"
			}
		}

		result.Phases = append(result.Phases, timing)
		seen[phase.name] = true
	}

	// Missing events are not zero-duration measurements.
	for _, name := range []string{
		"dns",
		"tcp",
		"tls",
		"response_wait",
		"body",
	} {
		if seen[name] {
			continue
		}

		timing := PhaseTiming{
			Name:  name,
			State: "unavailable",
		}

		if r.reused && (name == "dns" || name == "tcp" || name == "tls") {
			timing.State = "skipped"
			timing.Detail = "connection reused"
		}

		result.Phases = append(result.Phases, timing)
	}

	return result
}

func traceRequest(
	ctx context.Context,
	client *http.Client,
	target string,
) (result Result, err error) {
	start := time.Now()
	recorder := &traceRecorder{}

	defer func() {
		result.Elapsed = time.Since(start)
		result.Trace = recorder.snapshot()
	}()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		target,
		nil,
	)
	if err != nil {
		return result, fmt.Errorf("create request: %w", err)
	}

	req = req.WithContext(
		httptrace.WithClientTrace(req.Context(), recorder.hooks()),
	)

	resp, err := client.Do(req)
	if err != nil {
		return result, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	result.StatusCode = resp.StatusCode
	recorder.setProtocol(resp.Proto)

	recorder.begin("body", "")
	result.BytesRead, err = io.Copy(
		io.Discard,
		io.LimitReader(resp.Body, 64*1024),
	)
	recorder.end("body", "", err)

	if err != nil {
		return result, fmt.Errorf("read response: %w", err)
	}

	return result, nil
}
