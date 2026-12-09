// Package cli implements the stateless havnr SSH connector, initializer, local Web proxy, MCP stdio bridge, and Cloud linker.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/havnr/havnr-cli/internal/proxy"
	"github.com/havnr/havnr-cli/internal/ssh"
)

// Version is set by cmd/havnr from its ldflags-injected main.version.
var Version = "0.0.0-dev"

func usageText(ver string) string {
	return `havnr ` + ver + ` — stateless SSH connector & local proxy for Havnr Core

Usage:
  havnr [ssh-target] [--port 7799] [--no-open]
                                      pick or connect to an SSH server, initialize if needed,
                                      and proxy its Havnr Core Web UI on 127.0.0.1
  havnr init [ssh-target] [--force]   install Docker/Swarm & start havnr-core without opening proxy
  havnr mcp <ssh-target>              forward MCP stdio JSON-RPC to the server's havnr-core
  havnr link <ssh-target> <token|->   initialize if needed and connect a server to Havnr Cloud (hvne_...)
  havnr help | --help | --version | -v

Flags:
  -p, --ssh-port <port>               override remote SSH port
  --port <port>                       local proxy port (default 7799, auto-increments if busy)
  --no-open                           do not open browser automatically
  --force                             force service recreate during initialization

Environment:
  HAVNR_ACTOR                         actor recorded for havnr mcp calls (default mcp:stdio)
  HAVNR_SSH_COMMAND                   ssh binary to use (default ssh)
`
}

type IO struct {
	Stdin       *os.File
	Stdout      io.Writer
	Stderr      io.Writer
	Env         map[string]string
	Version     string
	SSHCommand  string
	SSHConfig   string
	OpenBrowser func(url string) error

	// testSocket makes every connector dial this Unix socket instead of tunnelling over SSH (tests only).
	testSocket string
}

func (ioOpts *IO) connector(target ssh.Target, batch bool) (*ssh.Connector, error) {
	opts := ssh.ConnectorOptions{Target: target, SSHCommand: ioOpts.sshCommand(), BatchMode: batch}
	if ioOpts.testSocket != "" {
		opts = opts.WithTestSocket(ioOpts.testSocket)
	}
	return ssh.NewConnector(opts)
}

func (ioOpts *IO) inFile() *os.File {
	if ioOpts.Stdin != nil {
		return ioOpts.Stdin
	}
	return os.Stdin
}

func (ioOpts *IO) outWriter() io.Writer {
	if ioOpts.Stdout != nil {
		return ioOpts.Stdout
	}
	return os.Stdout
}

func (ioOpts *IO) errWriter() io.Writer {
	if ioOpts.Stderr != nil {
		return ioOpts.Stderr
	}
	return os.Stderr
}

func (ioOpts *IO) envGet(k string) string {
	if ioOpts.Env != nil {
		return ioOpts.Env[k]
	}
	return os.Getenv(k)
}

func (ioOpts *IO) version() string {
	if strings.TrimSpace(ioOpts.Version) != "" {
		return ioOpts.Version
	}
	return Version
}

func (ioOpts *IO) sshCommand() string {
	if strings.TrimSpace(ioOpts.SSHCommand) != "" {
		return ioOpts.SSHCommand
	}
	if v := strings.TrimSpace(ioOpts.envGet("HAVNR_SSH_COMMAND")); v != "" {
		return v
	}
	return "ssh"
}

type parsedFlags struct {
	positionals  []string
	sshPort      int
	port         int
	portExplicit bool
	force        bool
	noOpen       bool
}

func parseArgs(argv []string) (parsedFlags, error) {
	p := parsedFlags{port: 7799}

	nextVal := func(i *int, flagName string) (string, error) {
		if *i+1 >= len(argv) {
			return "", fmt.Errorf("missing value for %s", flagName)
		}
		*i++
		return argv[*i], nil
	}

	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			p.positionals = append(p.positionals, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			p.positionals = append(p.positionals, arg)
			continue
		}
		name, val, hasEq := strings.Cut(arg, "=")
		needVal := func() (string, error) {
			if hasEq {
				return val, nil
			}
			return nextVal(&i, name)
		}

		switch name {
		case "-p", "--ssh-port":
			v, err := needVal()
			if err != nil {
				return p, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65535 {
				return p, errors.New("--ssh-port must be between 1 and 65535")
			}
			p.sshPort = n
		case "--port":
			v, err := needVal()
			if err != nil {
				return p, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return p, errors.New("--port must be between 0 and 65535")
			}
			p.port = n
			p.portExplicit = true
		case "--force":
			p.force = true
		case "--no-open":
			p.noOpen = true
		default:
			return p, fmt.Errorf("unknown flag: %s", name)
		}
	}
	return p, nil
}

func singleTargetPositional(positionals []string) (string, error) {
	if len(positionals) > 1 {
		return "", fmt.Errorf("unexpected argument %q (see `havnr --help`)", positionals[1])
	}
	if len(positionals) == 1 {
		return positionals[0], nil
	}
	return "", nil
}

func resolveTarget(rawTarget string, flags parsedFlags, allowInteractive bool, ioOpts IO) (ssh.Target, error) {
	if strings.TrimSpace(rawTarget) != "" {
		return ssh.NewTarget(rawTarget, flags.sshPort)
	}
	if !allowInteractive {
		return ssh.Target{}, errors.New("missing <ssh-target> (see `havnr --help`)")
	}

	entries := ssh.ParseSSHConfig(ssh.ParseOptions{ConfigPath: ioOpts.SSHConfig})
	picked, err := PickHost(BuildHostChoices(entries), ioOpts.inFile(), ioOpts.errWriter())
	if err != nil {
		return ssh.Target{}, err
	}
	return ssh.NewTarget(picked.SSHTarget, flags.sshPort)
}

func bindLocalListener(preferredPort int, explicit bool) (net.Listener, int, error) {
	maxTries := 20
	if explicit || preferredPort == 0 {
		maxTries = 1
	}
	var lastErr error
	for offset := 0; offset < maxTries; offset++ {
		tryPort := preferredPort + offset
		if tryPort > 65535 {
			break
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(proxyHost, strconv.Itoa(tryPort)))
		if err == nil {
			return ln, ln.Addr().(*net.TCPAddr).Port, nil
		}
		lastErr = err
		if !explicit && (errors.Is(err, syscall.EADDRINUSE) || strings.Contains(strings.ToLower(err.Error()), "address already in use")) {
			continue
		}
		return nil, 0, err
	}
	return nil, 0, lastErr
}

// proxyHost is the only address the local proxy binds: the Web UI and /mcp give
// full control of the server, so they never listen beyond this machine.
const proxyHost = "127.0.0.1"

func formatListenURL(port int) string {
	return fmt.Sprintf("http://%s:%d/", proxyHost, port)
}

func runProxySession(ctx context.Context, rawTarget string, flags parsedFlags, ioOpts IO) error {
	out := ioOpts.outWriter()
	errOut := ioOpts.errWriter()

	target, err := resolveTarget(rawTarget, flags, true, ioOpts)
	if err != nil {
		return err
	}

	isTTY := IsTTY(int(ioOpts.inFile().Fd()))
	conn, err := ioOpts.connector(target, !isTTY)
	if err != nil {
		return err
	}
	defer conn.Close()

	fmt.Fprintf(errOut, "Connecting to %s...\n", target.Label())
	health, err := conn.Health(ctx, 5*time.Second)
	if err != nil {
		if ssh.IsTunnelError(err) {
			return err
		}
		if !conn.TunnelAlive() {
			if sshErr := ssh.CheckSSH(ctx, conn); sshErr != nil {
				return fmt.Errorf("SSH connection to %s failed: %w", target.Label(), sshErr)
			}
		}
		if !isTTY {
			return fmt.Errorf("havnr-core is not running on %s (run `havnr init %s`)", target.Label(), target.SSHTarget)
		}
		ok, cErr := Confirm(fmt.Sprintf("havnr-core is not running on %s. Initialize server now?", target.Label()), true, ioOpts.inFile(), errOut)
		if cErr != nil || !ok {
			return nil
		}
		health, err = ssh.InitNode(ctx, conn, ssh.NodeOptions{
			Force:  flags.force,
			LogOut: errOut,
		})
		if err != nil {
			return err
		}
	}

	px := proxy.New(proxy.Options{DialContext: conn.DialContext})
	defer px.Close()

	ln, actualPort, err := bindLocalListener(flags.port, flags.portExplicit)
	if err != nil {
		return fmt.Errorf("failed to bind %s:%d: %w", proxyHost, flags.port, err)
	}
	defer ln.Close()

	webURL := formatListenURL(actualPort)
	nodeDesc := "havnr-core"
	if health != nil {
		if health.Version != "" {
			nodeDesc = "havnr-core v" + health.Version
		}
		if health.Hostname != "" {
			nodeDesc += " (" + health.Hostname + ")"
		}
	}

	fmt.Fprintf(out, "Connected: %s -> %s\n", target.Label(), nodeDesc)
	fmt.Fprintf(out, "Dashboard: %s\n", webURL)

	openFn := ioOpts.OpenBrowser
	if openFn == nil {
		openFn = OpenBrowser
	}
	if !flags.noOpen && isTTY {
		_ = openFn(webURL)
	}

	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()

	if isTTY {
		fmt.Fprintf(errOut, "Press 'o' to open browser, 'q' or Ctrl+C to disconnect.\n")
		stopKeys := WatchSessionKeys(ioOpts.inFile(), func() {
			_ = openFn(webURL)
		}, cancelSess)
		defer stopKeys()
	}

	srv := &http.Server{
		Handler:           px,
		ReadHeaderTimeout: 15 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return sessCtx },
	}

	doneShutdown := make(chan struct{})
	go func() {
		defer close(doneShutdown)
		<-sessCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
		return serveErr
	}
	<-doneShutdown
	return nil
}

func runInitCommand(ctx context.Context, rawTarget string, flags parsedFlags, ioOpts IO) error {
	out := ioOpts.outWriter()

	target, err := resolveTarget(rawTarget, flags, true, ioOpts)
	if err != nil {
		return err
	}

	isTTY := IsTTY(int(ioOpts.inFile().Fd()))
	conn, err := ioOpts.connector(target, !isTTY)
	if err != nil {
		return err
	}
	defer conn.Close()

	h, err := ssh.InitNode(ctx, conn, ssh.NodeOptions{
		Force:  flags.force,
		LogOut: out,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "✓ Server initialized (havnr-core v%s). Run `havnr %s` to open the dashboard.\n", h.Version, target.SSHTarget)
	return nil
}

func runMCPCommand(ctx context.Context, rawTarget string, flags parsedFlags, ioOpts IO) error {
	target, err := resolveTarget(rawTarget, flags, false, ioOpts)
	if err != nil {
		return err
	}

	conn, err := ioOpts.connector(target, true)
	if err != nil {
		return err
	}
	defer conn.Close()

	return proxy.RunMCPStdio(ctx, proxy.MCPStdioOptions{
		Client: conn.NewHTTPClient(120 * time.Second),
		In:     ioOpts.inFile(),
		Out:    ioOpts.outWriter(),
		Actor:  ioOpts.envGet("HAVNR_ACTOR"),
	})
}

func runLinkCommand(ctx context.Context, positionals []string, flags parsedFlags, ioOpts IO) error {
	out := ioOpts.outWriter()
	errOut := ioOpts.errWriter()

	if len(positionals) > 2 {
		return fmt.Errorf("unexpected argument %q (see `havnr --help`)", positionals[2])
	}
	var rawTarget, tok string
	if len(positionals) > 0 {
		rawTarget = positionals[0]
	}
	if len(positionals) > 1 {
		tok = positionals[1]
	}
	fromStdin := tok == "-"
	if fromStdin {
		raw, err := io.ReadAll(io.LimitReader(ioOpts.inFile(), 4096))
		if err != nil {
			return err
		}
		tok = strings.TrimSpace(string(raw))
	}
	if tok == "" {
		return errors.New("missing enrollment token (usage: `havnr link <ssh-target> <hvne_token>` or `-` for stdin)")
	}

	target, err := resolveTarget(rawTarget, flags, false, ioOpts)
	if err != nil {
		return err
	}

	isTTY := IsTTY(int(ioOpts.inFile().Fd())) && !fromStdin
	conn, err := ioOpts.connector(target, !isTTY)
	if err != nil {
		return err
	}
	defer conn.Close()

	st, err := ssh.LinkCloud(ctx, conn, tok, ssh.NodeOptions{
		Force:  flags.force,
		LogOut: errOut,
	})
	if err != nil {
		return err
	}
	label := st.ServerID
	if st.ServerName != "" {
		label = fmt.Sprintf("%s (%s)", st.ServerName, st.ServerID)
	}
	fmt.Fprintf(out, "✓ Linked %s to %s as %s\n", target.Label(), st.URL, label)
	return nil
}

// Run executes the havnr CLI and returns an exit code.
func Run(ctx context.Context, rawArgs []string, ioOpts IO) int {
	out := ioOpts.outWriter()
	errOut := ioOpts.errWriter()
	ver := ioOpts.version()

	for _, a := range rawArgs {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			_, _ = io.WriteString(out, usageText(ver))
			return 0
		}
		if a == "-v" || a == "-V" || a == "--version" {
			fmt.Fprintf(out, "havnr %s\n", ver)
			return 0
		}
	}

	var subcmd string
	rest := rawArgs
	if len(rawArgs) > 0 && !strings.HasPrefix(rawArgs[0], "-") {
		switch rawArgs[0] {
		case "help":
			_, _ = io.WriteString(out, usageText(ver))
			return 0
		case "version":
			fmt.Fprintf(out, "havnr %s\n", ver)
			return 0
		case "init", "mcp", "link":
			subcmd = rawArgs[0]
			rest = rawArgs[1:]
		}
	}

	if err := dispatch(ctx, subcmd, rest, ioOpts); err != nil {
		if errors.Is(err, ErrAborted) {
			return 0
		}
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	return 0
}

func dispatch(ctx context.Context, subcmd string, rest []string, ioOpts IO) error {
	flags, err := parseArgs(rest)
	if err != nil {
		return err
	}
	if subcmd == "link" {
		return runLinkCommand(ctx, flags.positionals, flags, ioOpts)
	}
	target, err := singleTargetPositional(flags.positionals)
	if err != nil {
		return err
	}
	switch subcmd {
	case "init":
		return runInitCommand(ctx, target, flags, ioOpts)
	case "mcp":
		return runMCPCommand(ctx, target, flags, ioOpts)
	default:
		return runProxySession(ctx, target, flags, ioOpts)
	}
}
