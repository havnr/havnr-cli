package ssh

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestOpenTunnelHonorsClearAllForwardingsWithoutDroppingUnixForward reproduces
// OpenSSH's exact ClearAllForwardings=yes semantics: passing -L on the same
// invocation as -o ClearAllForwardings=yes drops all -L forwardings, whereas
// attaching the Unix socket forward via `-O forward` on an established
// ControlMaster succeeds.
func TestOpenTunnelHonorsClearAllForwardingsWithoutDroppingUnixForward(t *testing.T) {
	tmp, err := os.MkdirTemp("", "havnr-tun-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)

	upstreamSock := filepath.Join(tmp, "upstream.sock")
	ln, err := net.Listen("unix", upstreamSock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/node/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"version":  "0.2.0",
			"arch":     "amd64",
			"hostname": "tunneled-box",
		})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	// Fake `ssh` binary enforcing OpenSSH behavior:
	// - `-M -S <ctl> ... -N`: creates <ctl> Unix socket and sleeps; if `-o ClearAllForwardings=yes`
	//   is present, any `-L` passed on this invocation is ignored (never bound).
	// - `-S <ctl> -O check`: succeeds iff <ctl> exists as a socket.
	// - `-S <ctl> -O forward -L <local>:<remote>`: symlinks/proxies <local> to upstreamSock.
	// - `-S <ctl> -O exit`: removes <ctl>.
	fakeSSH := filepath.Join(tmp, "fake-ssh.py")
	pyScript := `#!/usr/bin/env python3
import os, socket, sys, threading, time

args = sys.argv[1:]
ctl = ""
op = ""
forwards = []
clear_all = False
is_master = False

i = 0
while i < len(args):
    a = args[i]
    if a == "-M":
        is_master = True
    elif a == "-S" and i + 1 < len(args):
        ctl = args[i + 1]
        i += 1
    elif a == "-O" and i + 1 < len(args):
        op = args[i + 1]
        i += 1
    elif a == "-L" and i + 1 < len(args):
        forwards.append(args[i + 1])
        i += 1
    elif a == "-o" and i + 1 < len(args):
        if args[i + 1].lower() == "clearallforwardings=yes":
            clear_all = True
        i += 1
    i += 1

upstream = ` + `"` + upstreamSock + `"` + `

def proxy_unix(local_path):
    try:
        os.unlink(local_path)
    except FileNotFoundError:
        pass
    ls = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    ls.bind(local_path)
    os.chmod(local_path, 0o600)
    ls.listen(16)
    while True:
        try:
            client, _ = ls.accept()
        except OSError:
            break
        remote = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        remote.connect(upstream)
        def pump(src, dst):
            try:
                while True:
                    data = src.recv(4096)
                    if not data:
                        break
                    dst.sendall(data)
            except OSError:
                pass
            finally:
                try:
                    dst.shutdown(socket.SHUT_WR)
                except OSError:
                    pass
        threading.Thread(target=pump, args=(client, remote), daemon=True).start()
        threading.Thread(target=pump, args=(remote, client), daemon=True).start()

if op == "check":
    sys.exit(0 if (ctl and os.path.exists(ctl)) else 255)

if op == "exit":
    try:
        os.unlink(ctl)
    except FileNotFoundError:
        pass
    sys.exit(0)

if op == "forward":
    if not ctl or not os.path.exists(ctl) or clear_all or not forwards:
        sys.exit(255)
    local_sock = forwards[0].split(":", 1)[0]
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.connect(ctl)
    s.sendall((local_sock + "\n").encode())
    ack = s.recv(16)
    s.close()
    sys.exit(0 if ack == b"OK" else 255)

if is_master:
    # Enforce OpenSSH ClearAllForwardings=yes: any -L on the master command line is cleared!
    if not clear_all:
        sys.stderr.write("expected -o ClearAllForwardings=yes on master\n")
        sys.exit(255)
    try:
        os.unlink(ctl)
    except FileNotFoundError:
        pass
    cs = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    cs.bind(ctl)
    cs.listen(8)
    while True:
        conn, _ = cs.accept()
        line = conn.makefile().readline().strip()
        if line:
            t = threading.Thread(target=proxy_unix, args=(line,), daemon=True)
            t.start()
            deadline = time.time() + 2.0
            while time.time() < deadline and not os.path.exists(line):
                time.sleep(0.01)
            conn.sendall(b"OK")
        conn.close()

sys.exit(0)
`
	if err := os.WriteFile(fakeSSH, []byte(pyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	target, err := NewTarget("tunnel-box", 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnector(ConnectorOptions{
		Target:         target,
		SSHCommand:     fakeSSH,
		BatchMode:      true,
		ConnectTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	h, err := conn.Health(context.Background(), 3*time.Second)
	if err != nil {
		t.Fatalf("Health over ControlMaster tunnel failed: %v", err)
	}
	if !h.OK || h.Hostname != "tunneled-box" {
		t.Fatalf("unexpected health response: %+v", h)
	}
	if !conn.TunnelAlive() {
		t.Fatal("expected TunnelAlive() == true")
	}
}

func TestOpenTunnelFailureReturnsTunnelError(t *testing.T) {
	tmp := t.TempDir()
	failSSH := filepath.Join(tmp, "fail-ssh.sh")
	script := "#!/bin/sh\necho 'Permission denied (publickey).' >&2\nexit 255\n"
	if err := os.WriteFile(failSSH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	target, err := NewTarget("broken-host", 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnector(ConnectorOptions{
		Target:         target,
		SSHCommand:     failSSH,
		BatchMode:      true,
		ConnectTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, err = conn.Health(context.Background(), 2*time.Second)
	if err == nil {
		t.Fatal("expected Health to fail")
	}
	if !IsTunnelError(err) {
		t.Fatalf("expected TunnelError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "Permission denied (publickey).") {
		t.Fatalf("expected SSH stderr in error, got %q", err.Error())
	}
}

func TestValidateAndTightenControlDirRejectsSymlinksAndEnforces0700(t *testing.T) {
	base := t.TempDir()

	// Loose permissions owned by current user get tightened to 0700.
	dir := filepath.Join(base, "cm")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateAndTightenControlDir(dir); err != nil {
		t.Fatalf("expected valid directory to succeed, got %v", err)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("expected permissions tightened to 0700, got %04o", st.Mode().Perm())
	}

	// Symlink at the control directory path must fail closed.
	targetDir := filepath.Join(base, "real")
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(base, "sym")
	if err := os.Symlink(targetDir, symDir); err != nil {
		t.Fatal(err)
	}
	if err := validateAndTightenControlDir(symDir); err == nil {
		t.Fatal("expected symlink control directory to be rejected")
	}

	// Regular file at the control directory path must fail closed.
	filePath := filepath.Join(base, "file")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateAndTightenControlDir(filePath); err == nil {
		t.Fatal("expected regular file at control directory path to be rejected")
	}
}
