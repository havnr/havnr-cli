// Request guards for the loopback-only local proxy. The proxy has no login: it
// only listens on 127.0.0.1, so the threats are other websites in the user's
// browser (CSRF, WebSocket hijacking) and DNS rebinding, not other users.
package proxy

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// isLoopbackHost reports whether host (with or without a port) names this machine:
// localhost, *.localhost (browsers always resolve it locally), 127.0.0.0/8 or ::1.
func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if sh, _, err := net.SplitHostPort(h); err == nil {
		h = sh
	}
	h = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(h), "."), "["), "]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// hostAllowed rejects DNS rebinding: a page on evil.example that re-resolves to
// 127.0.0.1 still sends `Host: evil.example`, even for same-origin reads.
func hostAllowed(r *http.Request) bool {
	return isLoopbackHost(r.Host)
}

// isMutating reports whether method is anything outside the safe read allowlist.
func isMutating(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func normalizeHostForScheme(scheme, raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	if scheme == "https" {
		h = strings.TrimSuffix(h, ":443")
	} else if scheme == "http" {
		h = strings.TrimSuffix(h, ":80")
	}
	return h
}

// originAllowed reports whether the request's Origin is this proxy itself, or a
// local dev server that forwards to it with a loopback X-Forwarded-Host.
func originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return false
	}
	o, err := url.Parse(origin)
	if err != nil || (o.Scheme != "http" && o.Scheme != "https") || o.Host == "" {
		return false
	}
	want := normalizeHostForScheme(o.Scheme, o.Host)
	if normalizeHostForScheme(o.Scheme, r.Host) == want {
		return true
	}
	for _, fwd := range r.Header.Values("X-Forwarded-Host") {
		for _, part := range strings.Split(fwd, ",") {
			if isLoopbackHost(part) && normalizeHostForScheme(o.Scheme, part) == want {
				return true
			}
		}
	}
	return false
}

// guardRequest returns a non-empty reason when the request must be refused.
//   - Host must be loopback (DNS rebinding).
//   - A present Origin must be same-origin (cross-site reads and writes).
//   - Browser-capable mutations and WebSocket upgrades must carry a same-origin
//     Origin; /mcp is exempt because MCP clients send no Origin.
func guardRequest(r *http.Request) string {
	if !hostAllowed(r) {
		return "Host not allowed"
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 {
		return "Cross-origin request blocked"
	}
	hasOrigin := len(origins) == 1 && origins[0] != ""
	if hasOrigin && !originAllowed(r) {
		return "Cross-origin request blocked"
	}
	if !hasOrigin && r.URL.Path != mcpPath && (isMutating(r.Method) || isWebSocketUpgrade(r)) {
		return "Cross-origin request blocked"
	}
	return ""
}

// mcpPath is havnr-core's MCP Streamable HTTP endpoint, the only path MCP clients call.
const mcpPath = "/mcp"
