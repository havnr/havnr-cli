// Package proxy exposes a remote havnr-core admin.sock on a loopback TCP port,
// guarded against cross-site requests and DNS rebinding (see guard.go).
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"time"
)

type DialContextFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type Options struct {
	DialContext DialContextFunc
}

type Server struct {
	transport *http.Transport
	rp        *httputil.ReverseProxy
}

func New(opts Options) *Server {
	tr := &http.Transport{
		DialContext:         opts.DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}

	rp := &httputil.ReverseProxy{
		// FlushInterval 0 lets Go's ReverseProxy auto-flush text/event-stream and chunked streams
		// immediately without forcing a write syscall on every 32 KiB read of static JS/CSS assets.
		FlushInterval: 0,
		Transport:     tr,
		ErrorLog:      log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "unix"
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del("Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		},
	}

	return &Server{transport: tr, rp: rp}
}

func (s *Server) Close() error {
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if reason := guardRequest(r); reason != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": reason})
		return
	}
	s.rp.ServeHTTP(w, r)
}
