// MCP stdio bridge: forwards newline-delimited MCP JSON-RPC 2.0 stdio messages
// directly to a target server's havnr-core /mcp HTTP endpoint over admin.sock.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

const maxLineBytes = 16 * 1024 * 1024

type MCPStdioOptions struct {
	Client *http.Client
	In     io.Reader
	Out    io.Writer
	Actor  string
}

// inspectJSONRPC extracts the raw "id" member from a JSON-RPC object (defaulting
// to null when absent or unparseable) and reports whether the message is a
// notification (an object with "method" and no "id", per JSON-RPC 2.0 §4.1).
func inspectJSONRPC(line []byte) (id json.RawMessage, isNotification bool) {
	var env struct {
		ID     json.RawMessage `json:"id"`
		Method *string         `json:"method"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		return json.RawMessage("null"), false
	}
	if env.ID == nil {
		if env.Method != nil {
			return nil, true
		}
		return json.RawMessage("null"), false
	}
	trimmedID := bytes.TrimSpace(env.ID)
	if len(trimmedID) == 0 {
		return json.RawMessage("null"), false
	}
	return append(json.RawMessage(nil), trimmedID...), false
}

func isJSONRPCEnvelope(body []byte) bool {
	var env struct {
		JSONRPC string `json:"jsonrpc"`
	}
	return json.Unmarshal(body, &env) == nil && env.JSONRPC == "2.0"
}

func rpcErrLine(id json.RawMessage, code int, msg string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   map[string]any  `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error:   map[string]any{"code": code, "message": msg},
	})
	return b
}

// RunMCPStdio reads JSON-RPC messages line-by-line from In and forwards each to http://unix/mcp.
func RunMCPStdio(ctx context.Context, opts MCPStdioOptions) error {
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	actor := strings.TrimSpace(opts.Actor)
	if actor == "" {
		actor = "mcp:stdio"
	}

	var writeMu sync.Mutex
	writeLine := func(line []byte) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			return
		}
		// Ensure single-line JSON-RPC framing on stdout per MCP stdio spec; skip json.Compact
		// when the upstream response is already single-line JSON (99.9% of calls).
		if bytes.ContainsAny(trimmed, "\r\n") {
			var compact bytes.Buffer
			if json.Compact(&compact, trimmed) == nil {
				trimmed = compact.Bytes()
			}
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = out.Write(append(trimmed, '\n'))
	}

	var notifWG sync.WaitGroup
	defer notifWG.Wait()
	notifSem := make(chan struct{}, 8)

	dispatch := func(payload []byte, reqID json.RawMessage, isNotification bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/mcp", bytes.NewReader(payload))
		if err != nil {
			if !isNotification {
				writeLine(rpcErrLine(reqID, -32603, err.Error()))
			}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Havnr-Actor", actor)

		resp, err := opts.Client.Do(req)
		if err != nil {
			if !isNotification {
				writeLine(rpcErrLine(reqID, -32000, err.Error()))
			}
			return
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxLineBytes))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
			return
		}
		if (resp.StatusCode >= 200 && resp.StatusCode < 300) || isJSONRPCEnvelope(body) {
			if !isNotification {
				writeLine(body)
			}
			return
		}
		if isNotification {
			return
		}
		var errObj struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &errObj) == nil && errObj.Error != "" {
			msg = errObj.Error
		}
		writeLine(rpcErrLine(reqID, -32000, msg))
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		trimmed := bytes.TrimSpace(sc.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		payload := append([]byte(nil), trimmed...)
		reqID, isNotification := inspectJSONRPC(payload)
		if isNotification {
			notifWG.Add(1)
			go func(b []byte) {
				defer notifWG.Done()
				notifSem <- struct{}{}
				defer func() { <-notifSem }()
				dispatch(b, nil, true)
			}(payload)
			continue
		}
		dispatch(payload, reqID, false)
	}
	return sc.Err()
}
