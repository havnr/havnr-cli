package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(b)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func startFakeAdminSocket(t *testing.T) string {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "havnr-cli-")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/node/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"version":  "0.2.0",
			"arch":     "amd64",
			"hostname": "prod-node-1",
			"nodeId":   "node-1",
		})
	})
	mux.HandleFunc("POST /api/node/uplink", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !strings.HasPrefix(in["token"], "hvne_") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid token"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"configured": true,
			"connected":  true,
			"url":        "https://cloud.havnr.dev",
			"serverId":   "srv_123",
			"serverName": "prod-node-1",
		})
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
	})
	mux.HandleFunc("GET /api/tree", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"version":"0.2.0","servers":[]}`)
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.RemoveAll(sockDir)
	})
	return sock
}

func TestVersionAndHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--version"}, IO{Version: "0.2.0", Stdout: &out, Stderr: &errOut}); code != 0 || strings.TrimSpace(out.String()) != "havnr 0.2.0" {
		t.Fatalf("unexpected --version: code=%d out=%q", code, out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"--help"}, IO{Version: "0.3.0", Stdout: &out, Stderr: &errOut}); code != 0 || !strings.Contains(out.String(), "havnr init") || !strings.Contains(out.String(), "--force") || !strings.Contains(out.String(), "HAVNR_SSH_COMMAND") {
		t.Fatalf("unexpected --help: code=%d out=%q", code, out.String())
	}
}

func TestLinkMCPAndProxyAutoPort(t *testing.T) {
	sock := startFakeAdminSocket(t)

	// 1. havnr link
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"link", "node-1", "hvne_abc123"}, IO{
		Stdout:     &out,
		Stderr:     &errOut,
		testSocket: sock,
	})
	if code != 0 || !strings.Contains(out.String(), "prod-node-1 (srv_123)") {
		t.Fatalf("link failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	// 2. havnr mcp over pipe stdin
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(wPipe, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n")
	_ = wPipe.Close()

	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"mcp", "node-1"}, IO{
		Stdin:      rPipe,
		Stdout:     &out,
		Stderr:     &errOut,
		testSocket: sock,
	})
	_ = rPipe.Close()
	if code != 0 || !strings.Contains(out.String(), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("mcp failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	// 3. Occupy a port and verify proxy auto-increments when --port is not explicit
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	busyPort := occupied.Addr().(*net.TCPAddr).Port

	ln2, chosenPort, err := bindLocalListener(busyPort, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = ln2.Close()
	if chosenPort <= busyPort {
		t.Fatalf("expected auto-incremented port > %d, got %d", busyPort, chosenPort)
	}

	// 4. End-to-end proxy session against fake admin.sock
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rIdle, wIdle, _ := os.Pipe()
	defer rIdle.Close()
	defer wIdle.Close()

	var proxyOut, proxyErr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run(ctx, []string{"node-1", "--port", "0", "--no-open"}, IO{
			Stdin:      rIdle,
			Stdout:     &proxyOut,
			Stderr:     &proxyErr,
			testSocket: sock,
		})
	}()

	var dashboardURL string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(proxyOut.String(), "\n") {
			if strings.HasPrefix(line, "Dashboard: ") {
				dashboardURL = strings.TrimSpace(strings.TrimPrefix(line, "Dashboard: "))
				break
			}
		}
		if dashboardURL != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if dashboardURL == "" {
		t.Fatalf("proxy did not print Dashboard URL; out=%q err=%q", proxyOut.String(), proxyErr.String())
	}

	resp, err := http.Get(dashboardURL + "api/tree")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"version":"0.2.0"`) {
		t.Fatalf("unexpected proxied /api/tree: status=%d body=%q", resp.StatusCode, string(body))
	}

	cancel()
	select {
	case exitCode := <-done:
		if exitCode != 0 {
			t.Fatalf("expected clean exit 0, got %d (err=%q)", exitCode, proxyErr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not shut down cleanly")
	}
}
