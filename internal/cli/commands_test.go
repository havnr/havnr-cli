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
	"testing"
)

func runCLI(t *testing.T, args []string, opts IO) (int, string, string) {
	t.Helper()
	if opts.Env == nil {
		opts.Env = map[string]string{}
	}
	var out, errOut bytes.Buffer
	opts.Stdout, opts.Stderr = &out, &errOut
	code := Run(context.Background(), args, opts)
	return code, out.String(), errOut.String()
}

func TestParseArgs(t *testing.T) {
	p, err := parseArgs([]string{"prod", "-p", "2222", "--port=8080", "--no-open", "--", "--literal"})
	if err != nil {
		t.Fatal(err)
	}
	if p.sshPort != 2222 || p.port != 8080 || !p.portExplicit || !p.noOpen {
		t.Fatalf("unexpected flags: %+v", p)
	}
	if strings.Join(p.positionals, ",") != "prod,--literal" {
		t.Fatalf("positionals = %v", p.positionals)
	}

	p, err = parseArgs(nil)
	if err != nil || p.port != 7799 || p.portExplicit {
		t.Fatalf("default port: %+v %v", p, err)
	}

	for _, bad := range [][]string{
		{"--bogus"},
		{"--port"},
		{"--port", "70000"},
		{"--ssh-port", "0"},
		{"-p", "abc"},
	} {
		if _, err := parseArgs(bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestRunRejectsBadInvocations(t *testing.T) {
	missingSock := filepath.Join(t.TempDir(), "missing.sock")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--bogus"}, "unknown flag: --bogus"},
		{[]string{"prod", "extra"}, `unexpected argument "extra"`},
		{[]string{"init", "prod", "extra"}, `unexpected argument "extra"`},
		{[]string{"upgrade", "prod"}, `unexpected argument "prod"`},
		{[]string{"mcp", "prod", "extra"}, `unexpected argument "extra"`},
		{[]string{"link", "prod", "tok1", "extra"}, `unexpected argument "extra"`},
		{[]string{"mcp"}, "missing <ssh-target>"},
		{[]string{"link", "prod"}, "missing enrollment token"},
		{[]string{"prod"}, "havnr init prod"},
	} {
		code, _, errOut := runCLI(t, tc.args, IO{SSHCommand: "true", testSocket: missingSock})
		if code != 1 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("%v: code=%d stderr=%q, want %q", tc.args, code, errOut, tc.want)
		}
	}
}

func TestLinkTokenSources(t *testing.T) {
	sock := startFakeAdminSocket(t)

	// `-` reads the token from standard input (keeps it out of shell history).
	r, w, _ := os.Pipe()
	_, _ = io.WriteString(w, "  hvne_from_stdin\n")
	_ = w.Close()
	code, out, errOut := runCLI(t, []string{"link", "node-1", "-"}, IO{Stdin: r, testSocket: sock})
	_ = r.Close()
	if code != 0 || !strings.Contains(out, "srv_123") {
		t.Fatalf("stdin `-`: code=%d out=%q err=%q", code, out, errOut)
	}

	// A token argument works too.
	if code, out, errOut := runCLI(t, []string{"link", "node-1", "hvne_from_arg"}, IO{testSocket: sock}); code != 0 || !strings.Contains(out, "srv_123") {
		t.Fatalf("arg token: code=%d out=%q err=%q", code, out, errOut)
	}

	// The node's error message reaches the user.
	if code, _, errOut := runCLI(t, []string{"link", "node-1", "not-a-token"}, IO{testSocket: sock}); code != 1 || !strings.Contains(errOut, "invalid token") {
		t.Fatalf("bad token: code=%d err=%q", code, errOut)
	}
}

func TestLinkInitializesUninitializedHost(t *testing.T) {
	sockDir := t.TempDir()
	sock := filepath.Join(sockDir, "admin.sock")

	fakeScript := filepath.Join(sockDir, "fake-ssh.sh")
	// On "uname -sm", report Linux x86_64; on "sh -s", start admin.sock right away!
	var srv *http.Server
	t.Cleanup(func() {
		if srv != nil {
			_ = srv.Close()
		}
	})

	startLateSocket := func() {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/node/health", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": "0.2.0", "arch": "amd64", "hostname": "fresh-box"})
		})
		mux.HandleFunc("POST /api/node/uplink", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"configured": true,
				"connected":  true,
				"url":        "https://cloud.havnr.dev",
				"serverId":   "srv_fresh",
				"serverName": "fresh-box",
			})
		})
		srv = &http.Server{Handler: mux}
		go srv.Serve(ln)
	}

	triggerFile := filepath.Join(sockDir, "provisioned")
	scriptBody := "#!/bin/sh\n" +
		"last=\"\"\nfor a in \"$@\"; do last=\"$a\"; done\n" +
		"if [ \"$last\" = \"true\" ]; then exit 0; fi\n" +
		"if [ \"$last\" = \"uname -sm\" ]; then echo 'Linux x86_64'; exit 0; fi\n" +
		"cat >/dev/null\n" +
		"touch " + triggerFile + "\n" +
		"sleep 0.2\n"
	if err := os.WriteFile(fakeScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	doneWatch := make(chan struct{})
	defer close(doneWatch)
	go func() {
		for {
			select {
			case <-doneWatch:
				return
			default:
			}
			if _, err := os.Stat(triggerFile); err == nil {
				startLateSocket()
				return
			}
		}
	}()

	code, out, errOut := runCLI(t, []string{"link", "fresh-box", "hvne_fresh_tok"}, IO{
		SSHCommand: fakeScript,
		testSocket: sock,
	})
	if code != 0 || !strings.Contains(out, "srv_fresh") {
		t.Fatalf("expected havnr link to auto-init and link fresh host: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestTunnelFailureDoesNotMisreportUninitializedNode(t *testing.T) {
	tmp := t.TempDir()
	provisioned := filepath.Join(tmp, "provisioned")
	// Fake SSH where normal one-shot commands (`true`, `uname -sm`) would succeed,
	// but ControlMaster (`-M`) fails — simulating a local tunnel setup error.
	fakeSSH := filepath.Join(tmp, "fake-ssh.sh")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = \"-M\" ]; then\n" +
		"    echo 'StreamLocalBind failed' >&2\n" +
		"    exit 255\n" +
		"  fi\n" +
		"  if [ \"$a\" = \"sh -s\" ]; then\n" +
		"    touch " + provisioned + "\n" +
		"    exit 0\n" +
		"  fi\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runCLI(t, []string{"prod-box"}, IO{SSHCommand: fakeSSH})
	if code != 1 || !strings.Contains(errOut, "SSH tunnel to prod-box failed: StreamLocalBind failed") {
		t.Fatalf("proxy session should report tunnel error: code=%d err=%q", code, errOut)
	}
	if strings.Contains(errOut, "havnr-core is not running") {
		t.Fatalf("must not misreport havnr-core not running on tunnel failure: %q", errOut)
	}

	code, _, errOut = runCLI(t, []string{"link", "prod-box", "hvne_tok"}, IO{SSHCommand: fakeSSH})
	if code != 1 || !strings.Contains(errOut, "SSH tunnel to prod-box failed: StreamLocalBind failed") {
		t.Fatalf("link should report tunnel error: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(provisioned); err == nil {
		t.Fatal("link must not run InitNode when the SSH tunnel itself failed")
	}
}
