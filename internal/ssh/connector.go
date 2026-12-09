package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TunnelError reports a failure to establish the local SSH ControlMaster or
// Unix-socket forward (before reaching the remote admin.sock).
type TunnelError struct {
	Target string
	Detail string
	Cause  error
}

func (e *TunnelError) Error() string {
	return fmt.Sprintf("SSH tunnel to %s failed: %s", e.Target, e.Detail)
}

func (e *TunnelError) Unwrap() error {
	return e.Cause
}

// IsTunnelError reports whether err came from failing to establish the local SSH tunnel.
func IsTunnelError(err error) bool {
	var te *TunnelError
	return errors.As(err, &te)
}

type ConnectorOptions struct {
	Target         Target
	SSHCommand     string
	BatchMode      bool
	ConnectTimeout time.Duration
	// dialSocket, when set, makes the connector dial this Unix socket directly instead of
	// tunnelling to SocketPath over SSH. It exists only so tests can run without SSH.
	dialSocket string
}

// WithTestSocket returns opts wired to dial sock directly instead of over SSH (tests only).
func (opts ConnectorOptions) WithTestSocket(sock string) ConnectorOptions {
	opts.dialSocket = sock
	return opts
}

type activeTunnel struct {
	fwdSock string
	ctlSock string
	cmd     *exec.Cmd
	done    chan struct{}
	mu      sync.Mutex
	stderr  string
}

func (t *activeTunnel) alive() bool {
	if t == nil || t.cmd == nil {
		return false
	}
	select {
	case <-t.done:
		return false
	default:
		return true
	}
}

// Write collects the ControlMaster's stderr (last 4000 bytes). It is set as cmd.Stderr,
// so os/exec finishes copying before Wait returns and done closes: the error text is
// always complete when the tunnel is seen as dead.
func (t *activeTunnel) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stderr += string(p)
	if len(t.stderr) > 4000 {
		t.stderr = t.stderr[len(t.stderr)-4000:]
	}
	return len(p), nil
}

func (t *activeTunnel) getStderr() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(t.stderr)
}

func closeTunnel(t *activeTunnel) {
	if t == nil {
		return
	}
	if t.cmd != nil && t.cmd.Process != nil && t.alive() {
		_ = t.cmd.Process.Kill()
	}
	if t.ctlSock != "" {
		_ = os.Remove(t.ctlSock)
	}
	if t.fwdSock != "" {
		_ = os.Remove(t.fwdSock)
	}
}

var tunnelSeq uint64

// Connector manages a stateless single-server SSH Unix-socket tunnel (or local Unix socket dialer).
type Connector struct {
	opts       ConnectorOptions
	controlDir string
	tr         *http.Transport
	done       chan struct{}

	mu     sync.Mutex
	tun    *activeTunnel
	pend   chan struct{}
	closed bool
}

func validateAndTightenControlDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("unsafe SSH control socket directory: %s", dir)
	}
	if err := verifyControlDirOwnership(dir, st); err != nil {
		return err
	}
	if st.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("failed to secure SSH control socket directory %s: %w", dir, err)
		}
		st2, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if st2.Mode()&os.ModeSymlink != 0 || !st2.IsDir() || st2.Mode().Perm() != 0o700 {
			return fmt.Errorf("unsafe permissions %04o on SSH control socket directory: %s", st2.Mode().Perm(), dir)
		}
	}
	return nil
}

func ensureShortControlDir() (string, error) {
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("havnr-cm-%d", os.Getuid()))
	// Keep Unix domain socket paths well below macOS's 104-byte sun_path limit.
	if len(dir) > 64 {
		dir = filepath.Join("/tmp", fmt.Sprintf("havnr-cm-%d", os.Getuid()))
	}
	if err := validateAndTightenControlDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func NewConnector(opts ConnectorOptions) (*Connector, error) {
	ctlDir, err := ensureShortControlDir()
	if err != nil {
		return nil, err
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 20 * time.Second
	}
	c := &Connector{
		opts:       opts,
		controlDir: ctlDir,
		done:       make(chan struct{}),
	}
	c.tr = &http.Transport{
		DialContext:         c.DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
	return c, nil
}

func (c *Connector) Target() Target {
	return c.opts.Target
}

func (c *Connector) SSHCommand() string {
	if strings.TrimSpace(c.opts.SSHCommand) != "" {
		return c.opts.SSHCommand
	}
	return "ssh"
}

// TunnelAlive reports whether an SSH ControlMaster tunnel is currently established.
func (c *Connector) TunnelAlive() bool {
	c.mu.Lock()
	t := c.tun
	c.mu.Unlock()
	return t.alive()
}

func (c *Connector) sshBaseArgs() []string {
	var args []string
	if c.opts.BatchMode {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(args,
		"-o", "ClearAllForwardings=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
	)
	if c.opts.Target.SSHPort > 0 {
		args = append(args, "-p", strconv.Itoa(c.opts.Target.SSHPort))
	}
	return args
}

func (c *Connector) sharedCtlSock() string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s:%d", os.Getpid(), c.opts.Target.SSHTarget, c.opts.Target.SSHPort))
	tag := hex.EncodeToString(sum[:])[:12]
	return filepath.Join(c.controlDir, fmt.Sprintf("m-%s.s", tag))
}

// SpawnSSH prepares a one-shot remote command multiplexed over a shared ControlMaster.
func (c *Connector) SpawnSSH(ctx context.Context, remoteCmd string, stdin io.Reader) *exec.Cmd {
	ctl := c.sharedCtlSock()
	c.mu.Lock()
	if c.tun != nil && c.tun.alive() {
		if _, err := os.Stat(c.tun.ctlSock); err == nil {
			ctl = c.tun.ctlSock
		}
	}
	c.mu.Unlock()
	args := append([]string{}, c.sshBaseArgs()...)
	args = append(args,
		"-o", "ControlMaster=auto",
		"-o", "ControlPath="+ctl,
		"-o", "ControlPersist=120",
		"--",
		c.opts.Target.SSHTarget,
		remoteCmd,
	)
	cmd := exec.CommandContext(ctx, c.SSHCommand(), args...)
	cmd.Stdin = stdin
	return cmd
}

func (c *Connector) closeSharedMaster(timeout time.Duration) {
	if c.opts.dialSocket != "" {
		return
	}
	ctl := c.sharedCtlSock()
	if _, err := os.Stat(ctl); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = exec.CommandContext(ctx, c.SSHCommand(), "-F", "/dev/null", "-S", ctl, "-O", "exit", "--", c.opts.Target.SSHTarget).Run()
	_ = os.Remove(ctl)
}

func (c *Connector) CloseMaster() {
	c.Invalidate()
	c.closeSharedMaster(3 * time.Second)
}

func (c *Connector) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *Connector) tunnelErr(detail string, cause error) error {
	return &TunnelError{
		Target: c.opts.Target.Label(),
		Detail: detail,
		Cause:  cause,
	}
}

func (c *Connector) openTunnel(ctx context.Context) (*activeTunnel, error) {
	seq := atomic.AddUint64(&tunnelSeq, 1)
	ctlSock := filepath.Join(c.controlDir, fmt.Sprintf("t-%d-%d.s", os.Getpid(), seq))
	fwdSock := filepath.Join(c.controlDir, fmt.Sprintf("f-%d-%d.s", os.Getpid(), seq))
	_ = os.Remove(ctlSock)
	_ = os.Remove(fwdSock)

	// Start a clean ControlMaster with ClearAllForwardings=yes so user ssh_config
	// LocalForward/RemoteForward entries cannot conflict, then attach our 0600 Unix
	// socket forward via `-O forward` (OpenSSH's ClearAllForwardings also clears -L
	// passed on the initial command line).
	masterArgs := []string{
		"-M",
		"-S", ctlSock,
		"-o", "ControlPersist=no",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes",
		"-o", "StreamLocalBindMask=0177",
	}
	masterArgs = append(masterArgs, c.sshBaseArgs()...)
	masterArgs = append(masterArgs, "-N", "--", c.opts.Target.SSHTarget)

	cmd := exec.Command(c.SSHCommand(), masterArgs...)
	tun := &activeTunnel{
		fwdSock: fwdSock,
		ctlSock: ctlSock,
		cmd:     cmd,
		done:    make(chan struct{}),
	}
	cmd.Stderr = tun
	// Bound Wait if a child of ssh (e.g. a ProxyCommand) keeps stderr open.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, c.tunnelErr(err.Error(), err)
	}
	go func() {
		_ = cmd.Wait()
		close(tun.done)
	}()

	tCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()

	masterReady := false
	for tCtx.Err() == nil && !c.isClosed() && tun.alive() {
		if st, err := os.Stat(ctlSock); err == nil && (st.Mode()&os.ModeSocket) != 0 {
			chk := exec.CommandContext(tCtx, c.SSHCommand(), "-F", "/dev/null", "-S", ctlSock, "-O", "check", "--", "localhost")
			if chk.Run() == nil {
				masterReady = true
				break
			}
		}
		select {
		case <-tCtx.Done():
		case <-c.done:
		case <-tun.done:
		case <-time.After(15 * time.Millisecond):
		}
	}
	if !masterReady {
		closeTunnel(tun)
		<-tun.done
		detail := tun.getStderr()
		if detail == "" {
			if tCtx.Err() != nil {
				detail = "timed out waiting for SSH ControlMaster"
			} else {
				detail = "SSH ControlMaster exited before becoming ready"
			}
		}
		return nil, c.tunnelErr(detail, tCtx.Err())
	}

	fwdCmd := exec.CommandContext(tCtx, c.SSHCommand(),
		"-F", "/dev/null",
		"-S", ctlSock,
		"-O", "forward",
		"-L", fmt.Sprintf("%s:%s", fwdSock, SocketPath),
		"--", "localhost",
	)
	var fwdStderr bytes.Buffer
	fwdCmd.Stderr = &fwdStderr
	if err := fwdCmd.Run(); err != nil {
		closeTunnel(tun)
		<-tun.done
		detail := strings.TrimSpace(fwdStderr.String())
		if detail == "" {
			detail = tun.getStderr()
		}
		if detail == "" {
			detail = err.Error()
		}
		return nil, c.tunnelErr(detail, err)
	}
	if st, err := os.Stat(fwdSock); err != nil || (st.Mode()&os.ModeSocket) == 0 {
		closeTunnel(tun)
		<-tun.done
		detail := tun.getStderr()
		if detail == "" {
			detail = "forwarded Unix socket was not created"
		}
		return nil, c.tunnelErr(detail, err)
	}
	return tun, nil
}

func (c *Connector) ensureTunnel(ctx context.Context) (*activeTunnel, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, fmt.Errorf("SSH connector is closed")
		}
		if c.tun != nil {
			if c.tun.alive() {
				t := c.tun
				c.mu.Unlock()
				return t, nil
			}
			closeTunnel(c.tun)
			c.tun = nil
		}
		if c.pend != nil {
			wait := c.pend
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := make(chan struct{})
		c.pend = wait
		c.mu.Unlock()

		tun, err := c.openTunnel(ctx)

		c.mu.Lock()
		c.pend = nil
		wasClosed := c.closed
		if err == nil && !wasClosed {
			c.tun = tun
		}
		close(wait)
		c.mu.Unlock()

		if err == nil && wasClosed {
			closeTunnel(tun)
			<-tun.done
			return nil, fmt.Errorf("SSH connector is closed")
		}
		return tun, err
	}
}

// DialContext connects to the target server's havnr-core admin.sock over the SSH tunnel.
func (c *Connector) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	if c.opts.dialSocket != "" {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", c.opts.dialSocket)
		if err != nil {
			return nil, fmt.Errorf("Cannot reach %s on %s: %v", SocketPath, c.opts.Target.SSHTarget, err)
		}
		return conn, nil
	}
	tun, err := c.ensureTunnel(ctx)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", tun.fwdSock)
	if err != nil && !tun.alive() {
		c.Invalidate()
		tun, err = c.ensureTunnel(ctx)
		if err != nil {
			return nil, err
		}
		conn, err = d.DialContext(ctx, "unix", tun.fwdSock)
	}
	if err != nil {
		return nil, fmt.Errorf("Cannot reach %s on %s: %v", SocketPath, c.opts.Target.SSHTarget, err)
	}
	return conn, nil
}

// NewHTTPClient returns an http.Client wired to the target node's admin.sock
// using the connector's shared transport.
func (c *Connector) NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: c.tr,
	}
}

// Health probes GET /api/node/health on the target node's admin.sock.
// When tunnelling over SSH, it establishes the SSH ControlMaster tunnel using
// ConnectTimeout first so slow SSH handshakes are not cut short by the HTTP probe
// timeout and local tunnel failures surface as *TunnelError rather than generic
// net/http deadline errors.
func (c *Connector) Health(ctx context.Context, timeout time.Duration) (*CoreHealth, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if c.opts.dialSocket == "" {
		if _, err := c.ensureTunnel(ctx); err != nil {
			return nil, err
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix/api/node/health", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.NewHTTPClient(timeout).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("havnr-core health returned HTTP %d", resp.StatusCode)
	}
	var h CoreHealth
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

func (c *Connector) Invalidate() {
	c.mu.Lock()
	existing := c.tun
	c.tun = nil
	c.mu.Unlock()
	if existing != nil {
		closeTunnel(existing)
	}
	if c.tr != nil {
		c.tr.CloseIdleConnections()
	}
}

func (c *Connector) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	close(c.done)
	existing := c.tun
	c.tun = nil
	c.mu.Unlock()

	if existing != nil {
		closeTunnel(existing)
	}
	if c.tr != nil {
		c.tr.CloseIdleConnections()
	}
	c.closeSharedMaster(2 * time.Second)
	return nil
}
