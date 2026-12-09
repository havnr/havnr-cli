package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startMockCoreUnix(t *testing.T) (string, DialContextFunc) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "havnr-px-")
	if err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(sockDir, "admin.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><title>Havnr Core</title>")
		case "/api/node/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/api/node/snapshot":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "0.2.0", "origin": r.Header.Get("Origin"), "host": r.Host})
		case "/api/node/events/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: ready\ndata: {\"seq\":1}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		case "/api/projects":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"p1"}`)
		case "/api/services/s1/terminal":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijacker", 500)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			buf := make([]byte, 64)
			n, _ := rw.Read(buf)
			if n > 0 {
				_, _ = conn.Write([]byte("pty:" + string(buf[:n])))
			}
		case "/mcp":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
		default:
			http.NotFound(w, r)
		}
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.RemoveAll(sockDir)
	})

	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sockPath)
	}
	return sockPath, dial
}

func TestLoopbackProxySecurityAndStreaming(t *testing.T) {
	_, dial := startMockCoreUnix(t)
	px := New(Options{DialContext: dial})
	defer px.Close()

	ts := httptest.NewServer(px)
	defer ts.Close()

	// 1. Passwordless GET /api/node/snapshot succeeds on loopback
	resp, err := http.Get(ts.URL + "/api/node/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// 2. Cross-origin mutation and cross-origin GET /api/node/snapshot are blocked (403)
	for _, m := range []string{http.MethodPost, http.MethodGet} {
		pth := "/api/projects"
		if m == http.MethodGet {
			pth = "/api/node/snapshot"
		}
		req, _ := http.NewRequest(m, ts.URL+pth, strings.NewReader(`{}`))
		req.Header.Set("Origin", "https://evil.example")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for cross-origin %s %s, got %d", m, pth, res.StatusCode)
		}
	}

	// 3. Same-origin mutation succeeds
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/projects", strings.NewReader(`{}`))
	req.Header.Set("Origin", ts.URL)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for same-origin POST, got %d", res.StatusCode)
	}

	// 4. SSE /api/node/events/stream flushes immediately
	sResp, err := http.Get(ts.URL + "/api/node/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(sResp.Body)
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), "event: ready") {
		t.Fatalf("expected SSE event: ready, got %q", sc.Text())
	}
	sResp.Body.Close()

	// 5. Raw HTTP/1.1 Upgrade: websocket bidirectional passthrough
	addr := strings.TrimPrefix(ts.URL, "http://")
	rawConn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_, _ = fmt.Fprintf(rawConn, "GET /api/services/s1/terminal HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", addr, ts.URL)
	br := bufio.NewReader(rawConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	_, _ = rawConn.Write([]byte("ls"))
	out := make([]byte, 32)
	n, err := br.Read(out)
	if err != nil || string(out[:n]) != "pty:ls" {
		t.Fatalf("expected pty:ls over upgraded stream, got %q (%v)", string(out[:n]), err)
	}
}

func TestGuardBlocksRebindingAndCrossSiteRequests(t *testing.T) {
	_, dial := startMockCoreUnix(t)
	px := New(Options{DialContext: dial})
	defer px.Close()
	ts := httptest.NewServer(px)
	defer ts.Close()
	addr := strings.TrimPrefix(ts.URL, "http://")

	do := func(method, path string, headers map[string]string) int {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		for k, v := range headers {
			if k == "Host" {
				req.Host = v
			} else {
				req.Header.Set(k, v)
			}
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		want    int
	}{
		// DNS rebinding: same-origin GET without Origin, but Host is the attacker's name.
		{"rebinding read", "GET", "/api/node/snapshot", map[string]string{"Host": "evil.example:" + strings.Split(addr, ":")[1]}, 403},
		{"rebinding mcp", "POST", "/mcp", map[string]string{"Host": "evil.example"}, 403},
		{"localhost name", "GET", "/api/node/snapshot", map[string]string{"Host": "localhost"}, 200},
		{"*.localhost reverse proxy", "GET", "/api/node/snapshot", map[string]string{"Host": "havnr.localhost"}, 200},
		{"ipv6 loopback", "GET", "/api/node/snapshot", map[string]string{"Host": "[::1]:7799"}, 200},
		{"health passes through to core", "GET", "/api/node/health", nil, 200},
		// Mutations need a same-origin Origin; MCP clients send none and are allowed.
		{"mutation without origin", "POST", "/api/projects", nil, 403},
		{"cross-site mutation", "POST", "/api/projects", map[string]string{"Origin": "https://evil.example"}, 403},
		{"mcp without origin", "POST", "/mcp", nil, 200},
		{"cross-site mcp", "POST", "/mcp", map[string]string{"Origin": "https://evil.example"}, 403},
		// Local dev server: loopback Host plus loopback X-Forwarded-Host matching Origin.
		{"dev proxy", "POST", "/api/projects", map[string]string{"Origin": "http://127.0.0.1:5173", "X-Forwarded-Host": "127.0.0.1:5173"}, 201},
		{"non-loopback forwarded host", "POST", "/api/projects", map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example"}, 403},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.headers); got != c.want {
			t.Errorf("%s: %s %s = %d, want %d", c.name, c.method, c.path, got, c.want)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.1:7799": true, "127.8.9.10": true, "[::1]:80": true, "::1": true,
		"localhost": true, "LOCALHOST:7799": true, "app.localhost": true, "localhost.": true,
		"evil.example": false, "localhost.evil.example": false, "10.0.0.1": false, "0.0.0.0": false, "": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}
