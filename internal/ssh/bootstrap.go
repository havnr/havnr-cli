package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/havnr/havnr-cli/bootstrap"
)

func NormalizeArch(machine string) string {
	switch strings.ToLower(strings.TrimSpace(machine)) {
	case "x86_64", "amd64", "x64":
		return "amd64"
	case "aarch64", "arm64", "armv8", "armv8l":
		return "arm64"
	default:
		return ""
	}
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

func runCapture(cmd *exec.Cmd) (string, error) {
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), nil
	}
	detail := strings.TrimSpace(string(out))
	if detail == "" {
		detail = fmt.Sprintf("exit %d", exitCodeOf(err))
	}
	return "", errors.New(detail)
}

// CheckSSH verifies that the target accepts an SSH command. Everything else (Docker, Swarm,
// the core container) is checked and fixed by the provision scripts themselves.
func CheckSSH(ctx context.Context, conn *Connector) error {
	pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	_, err := runCapture(conn.SpawnSSH(pCtx, "true", nil))
	return err
}

type NodeOptions struct {
	Force  bool
	LogOut io.Writer
}

func probeTargetArch(ctx context.Context, conn *Connector, logOut io.Writer) error {
	target := conn.Target()
	fmt.Fprintf(logOut, "==> Connecting to %s\n", target.Label())
	uOut, err := runCapture(conn.SpawnSSH(ctx, "uname -sm", nil))
	if err != nil {
		return fmt.Errorf("SSH connection failed: %w", err)
	}
	trimmed := strings.TrimSpace(uOut)
	fields := strings.Fields(trimmed)
	var osName, machine string
	if len(fields) > 0 {
		osName = fields[0]
	}
	if len(fields) > 1 {
		machine = fields[1]
	}
	fmt.Fprintf(logOut, "    remote: %s\n", trimmed)
	if strings.ToLower(osName) != "linux" {
		return fmt.Errorf("unsupported remote OS: %s", osName)
	}
	if NormalizeArch(machine) == "" {
		return fmt.Errorf("unsupported remote architecture: %s", machine)
	}
	return nil
}

// waitCoreHealthy polls admin.sock health until havnr-core reports ok or the timeout passes.
func waitCoreHealthy(ctx context.Context, conn *Connector, logOut io.Writer, timeout time.Duration) (*CoreHealth, error) {
	// Drop any pre-existing SSH ControlMaster and tunnel so a fresh SSH session
	// picks up group membership changes (usermod -aG havnr) applied during init.
	conn.CloseMaster()
	fmt.Fprint(logOut, "==> Waiting for havnr-core health check...\n")
	deadline := time.Now().Add(timeout)
	var lastErr string
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		h, err := conn.Health(ctx, 5*time.Second)
		if err == nil && h != nil && h.OK {
			fmt.Fprintf(logOut, "==> Ready: havnr-core v%s on %s (%s)\n", h.Version, h.Hostname, h.Arch)
			return h, nil
		}
		if err != nil {
			lastErr = err.Error()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if lastErr == "" {
		lastErr = "timed out waiting for admin.sock health"
	}
	return nil, errors.New(lastErr)
}

// postNodeJSON POSTs a JSON body to havnr-core over admin.sock and decodes the
// response into out. Non-2xx responses become errors carrying core's message.
func postNodeJSON(ctx context.Context, conn *Connector, path, actor string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Havnr-Actor", actor)

	resp, err := conn.NewHTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && errObj.Error != "" {
			return errors.New(errObj.Error)
		}
		return fmt.Errorf("POST %s failed (HTTP %d)", path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// InitNode installs Docker (if missing), prepares Swarm + overlay network, starts havnr-core, and verifies health.
func InitNode(ctx context.Context, conn *Connector, opts NodeOptions) (*CoreHealth, error) {
	logOut := opts.LogOut
	if logOut == nil {
		logOut = io.Discard
	}

	if err := probeTargetArch(ctx, conn, logOut); err != nil {
		return nil, err
	}

	cmd := conn.SpawnSSH(ctx, "sh -s", strings.NewReader(bootstrap.ProvisionScript(opts.Force)))
	cmd.Stdout = logOut
	cmd.Stderr = logOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("server initialization failed (exit %d)", exitCodeOf(err))
	}

	return waitCoreHealthy(ctx, conn, logOut, initHealthTimeout)
}

const initHealthTimeout = 45 * time.Second

// LinkCloud initializes havnr-core if it is not yet running on the host, then
// enrolls the node with Havnr Cloud via its admin.sock API.
func LinkCloud(ctx context.Context, conn *Connector, token string, opts NodeOptions) (UplinkStatus, error) {
	if h, err := conn.Health(ctx, 5*time.Second); err != nil || h == nil || !h.OK {
		if IsTunnelError(err) {
			return UplinkStatus{}, err
		}
		if !conn.TunnelAlive() {
			if sshErr := CheckSSH(ctx, conn); sshErr != nil {
				return UplinkStatus{}, fmt.Errorf("SSH connection to %s failed: %w", conn.Target().Label(), sshErr)
			}
		}
		if _, initErr := InitNode(ctx, conn, opts); initErr != nil {
			return UplinkStatus{}, initErr
		}
	}
	var st UplinkStatus
	err := postNodeJSON(ctx, conn, "/api/node/uplink", "cli:link", map[string]string{
		"token": strings.TrimSpace(token),
	}, &st)
	if err != nil {
		return UplinkStatus{}, err
	}
	return st, nil
}
