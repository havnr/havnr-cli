package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunStdioForwardsCompactsAndPreservesErrorIDs(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "havnr-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)

	sockPath := filepath.Join(sockDir, "admin.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s := string(raw)
		switch {
		case strings.Contains(s, "notifications/initialized"):
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(s, "notifications/fail"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"ignored for notification"}`)
		case strings.Contains(s, "invalid_req"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":42,"error":{"code":-32600,"message":"Invalid Request"}}`)
		case strings.Contains(s, "server_boom"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":"upstream unavailable"}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			// Multi-line JSON body should be compacted to a single line on stdout.
			_, _ = io.WriteString(w, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {\"actor\": \""+r.Header.Get("X-Havnr-Actor")+"\"}\n}\n")
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	hc := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/fail"}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":42,"method":"invalid_req"}`,
		`{"jsonrpc":"2.0","id":"req-9","method":"server_boom"}`,
		"",
	}, "\n")
	var out bytes.Buffer
	if err := RunMCPStdio(context.Background(), MCPStdioOptions{
		Client: hc,
		In:     strings.NewReader(input),
		Out:    &out,
		Actor:  "test-agent",
	}); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 response lines (2 notifications suppressed), got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"actor":"test-agent"`) {
		t.Fatalf("unexpected ping response: %s", lines[0])
	}
	// Core's 400 JSON-RPC error must pass through unwrapped with its id & -32600 code intact.
	var err400 struct {
		ID    int `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &err400); err != nil || err400.ID != 42 || err400.Error.Code != -32600 {
		t.Fatalf("expected unwrapped -32600 for id 42, got %s (err=%v)", lines[1], err)
	}
	// Non-JSON-RPC 502 error must preserve string request id "req-9".
	if !strings.Contains(lines[2], `"id":"req-9"`) || !strings.Contains(lines[2], `"upstream unavailable"`) {
		t.Fatalf("expected id req-9 preserved on 502 error, got %s", lines[2])
	}
}

type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("tunnel disconnected")
}

func TestRunStdioTransportFailurePreservesIDAndDropsNotifications(t *testing.T) {
	hc := &http.Client{Transport: failingRoundTripper{}}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"notifications/cancelled"}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := RunMCPStdio(context.Background(), MCPStdioOptions{
		Client: hc,
		In:     strings.NewReader(input),
		Out:    &out,
	}); err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(out.String())
	if !strings.Contains(got, `"id":7`) || !strings.Contains(got, "tunnel disconnected") || strings.Contains(got, "\n") {
		t.Fatalf("expected single error line for id 7, got %q", got)
	}
}
