// Interactive SSH host selection, confirmation prompts, and session hotkeys.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/havnr/havnr-cli/internal/ssh"
)

var ErrAborted = errors.New("cancelled")

type HostChoice struct {
	SSHTarget string
	Detail    string
}

func BuildHostChoices(entries []ssh.SshHostEntry) []HostChoice {
	var out []HostChoice
	for _, e := range entries {
		var parts []string
		if e.User != nil && *e.User != "" && e.Hostname != nil && *e.Hostname != "" {
			parts = append(parts, *e.User+"@"+*e.Hostname)
		} else if e.Hostname != nil && *e.Hostname != "" {
			parts = append(parts, *e.Hostname)
		}
		if e.Port != nil && *e.Port > 0 && *e.Port != 22 {
			parts = append(parts, fmt.Sprintf("port %d", *e.Port))
		}
		out = append(out, HostChoice{
			SSHTarget: e.Alias,
			Detail:    strings.Join(parts, " · "),
		})
	}
	return out
}

func filterChoices(all []HostChoice, q string) []HostChoice {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return all
	}
	var out []HostChoice
	for _, c := range all {
		if strings.Contains(strings.ToLower(c.SSHTarget), q) || strings.Contains(strings.ToLower(c.Detail), q) {
			out = append(out, c)
		}
	}
	return out
}

// PickHost renders an interactive arrow-key / filterable host selector in raw TTY mode,
// falling back to a simple line prompt if raw mode is unavailable.
func PickHost(choices []HostChoice, in *os.File, out io.Writer) (HostChoice, error) {
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stderr
	}
	fd := int(in.Fd())
	if !IsTTY(fd) {
		return HostChoice{}, errors.New("no SSH target specified (pass `havnr <ssh-host>` when non-interactive)")
	}

	restore, err := enableRaw(fd)
	if err != nil {
		return pickHostLineFallback(choices, in, out)
	}
	defer restore()

	return pickHostRaw(choices, in, out)
}

func pickHostRaw(choices []HostChoice, in io.Reader, out io.Writer) (HostChoice, error) {
	query := ""
	cursor := 0
	renderedLines := 0
	const maxVisible = 10

	// Disable line auto-wrap while rendering selector rows so narrow terminals
	// never wrap one logical row onto two physical lines and break cursor-up clearing.
	defer fmt.Fprint(out, "\x1b[?7h")

	clearRendered := func() {
		if renderedLines > 0 {
			fmt.Fprintf(out, "\x1b[%dA\r\x1b[J", renderedLines)
			renderedLines = 0
		}
	}

	render := func() []HostChoice {
		clearRendered()
		fmt.Fprint(out, "\x1b[?7l")
		defer fmt.Fprint(out, "\x1b[?7h")

		filtered := filterChoices(choices, query)
		if cursor >= len(filtered) {
			cursor = len(filtered) - 1
		}
		if cursor < 0 {
			cursor = 0
		}

		lines := 0
		prompt := query
		if prompt == "" {
			fmt.Fprintf(out, "\r\x1b[1mSelect SSH server\x1b[0m \x1b[2m(↑/↓ move, type filter or user@host, Enter connect, Esc quit)\x1b[0m\n")
		} else {
			fmt.Fprintf(out, "\r\x1b[1mSelect SSH server:\x1b[0m %s\n", prompt)
		}
		lines++

		if len(filtered) == 0 {
			if strings.TrimSpace(query) != "" {
				fmt.Fprintf(out, "\r  \x1b[32m❯\x1b[0m Connect to \x1b[1m%s\x1b[0m\n", strings.TrimSpace(query))
			} else {
				fmt.Fprintf(out, "\r  \x1b[2mNo ~/.ssh/config hosts found — type user@host and press Enter\x1b[0m\n")
			}
			lines++
		} else {
			start := 0
			if cursor >= maxVisible {
				start = cursor - maxVisible + 1
			}
			end := start + maxVisible
			if end > len(filtered) {
				end = len(filtered)
			}
			for i := start; i < end; i++ {
				item := filtered[i]
				prefix := "   "
				label := item.SSHTarget
				if i == cursor {
					prefix = " \x1b[32m❯\x1b[0m "
					label = "\x1b[1m" + item.SSHTarget + "\x1b[0m"
				}
				if item.Detail != "" {
					fmt.Fprintf(out, "\r%s%s \x1b[2m(%s)\x1b[0m\n", prefix, label, item.Detail)
				} else {
					fmt.Fprintf(out, "\r%s%s\n", prefix, label)
				}
				lines++
			}
		}
		renderedLines = lines
		return filtered
	}

	filtered := render()
	buf := make([]byte, 32)
	for {
		n, rerr := in.Read(buf)
		if rerr != nil {
			clearRendered()
			if errors.Is(rerr, io.EOF) {
				return HostChoice{}, ErrAborted
			}
			return HostChoice{}, rerr
		}
		if n == 0 {
			continue
		}
		b := buf[:n]

		// Ctrl+C / Ctrl+D
		if b[0] == 3 || b[0] == 4 {
			clearRendered()
			return HostChoice{}, ErrAborted
		}
		// Esc or ANSI / application-cursor arrow sequences
		if b[0] == 27 {
			if n == 1 {
				clearRendered()
				return HostChoice{}, ErrAborted
			}
			if n >= 3 && (b[1] == '[' || b[1] == 'O') {
				switch b[2] {
				case 'A': // Up
					if cursor > 0 {
						cursor--
					}
				case 'B': // Down
					if cursor+1 < len(filtered) {
						cursor++
					}
				}
				filtered = render()
			}
			continue
		}
		// Enter (\r or \n)
		if b[0] == '\r' || b[0] == '\n' {
			clearRendered()
			if len(filtered) > 0 && cursor >= 0 && cursor < len(filtered) {
				return filtered[cursor], nil
			}
			q := strings.TrimSpace(query)
			if q != "" {
				return HostChoice{SSHTarget: q}, nil
			}
			filtered = render()
			continue
		}
		// Ctrl+U: clear query
		if b[0] == 21 {
			if len(query) > 0 {
				query = ""
				cursor = 0
				filtered = render()
			}
			continue
		}
		// Backspace / Ctrl+H
		if b[0] == 127 || b[0] == 8 {
			if len(query) > 0 {
				_, size := utf8.DecodeLastRuneInString(query)
				query = query[:len(query)-size]
				cursor = 0
				filtered = render()
			}
			continue
		}
		// Printable rune(s)
		for len(b) > 0 {
			r, size := utf8.DecodeRune(b)
			b = b[size:]
			if r >= 0x20 && r != 0x7f {
				query += string(r)
				cursor = 0
			}
		}
		filtered = render()
	}
}

func pickHostLineFallback(choices []HostChoice, in io.Reader, out io.Writer) (HostChoice, error) {
	if len(choices) > 0 {
		fmt.Fprintln(out, "Configured SSH hosts:")
		for i, c := range choices {
			if c.Detail != "" {
				fmt.Fprintf(out, "  [%d] %s (%s)\n", i+1, c.SSHTarget, c.Detail)
			} else {
				fmt.Fprintf(out, "  [%d] %s\n", i+1, c.SSHTarget)
			}
		}
		fmt.Fprint(out, "Enter number or SSH target (user@host): ")
	} else {
		fmt.Fprint(out, "Enter SSH target (user@host): ")
	}
	sc := bufio.NewScanner(in)
	if !sc.Scan() {
		return HostChoice{}, ErrAborted
	}
	ans := strings.TrimSpace(sc.Text())
	if ans == "" {
		if len(choices) > 0 {
			return choices[0], nil
		}
		return HostChoice{}, ErrAborted
	}
	if idx, err := strconv.Atoi(ans); err == nil && idx >= 1 && idx <= len(choices) {
		return choices[idx-1], nil
	}
	return HostChoice{SSHTarget: ans}, nil
}

// Confirm asks a [Y/n] question on a TTY (defaulting to defaultYes on empty Enter).
func Confirm(prompt string, defaultYes bool, in *os.File, out io.Writer) (bool, error) {
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stderr
	}
	suffix := "[y/N]"
	if defaultYes {
		suffix = "[Y/n]"
	}
	fmt.Fprintf(out, "%s %s ", prompt, suffix)

	sc := bufio.NewScanner(in)
	if !sc.Scan() {
		fmt.Fprintln(out)
		return false, ErrAborted
	}
	ans := strings.ToLower(strings.TrimSpace(sc.Text()))
	if ans == "" {
		return defaultYes, nil
	}
	return ans == "y" || ans == "yes", nil
}

// WatchSessionKeys listens for 'o' (re-open browser) and 'q' / Ctrl+C (quit)
// while proxying on a TTY. The returned stop function synchronously restores
// terminal mode before Run returns, preventing a race with os.Exit.
func WatchSessionKeys(in *os.File, onOpen func(), onQuit func()) func() {
	if in == nil {
		in = os.Stdin
	}
	fd := int(in.Fd())
	if !IsTTY(fd) {
		return func() {}
	}
	restore, err := enableRaw(fd)
	if err != nil {
		return func() {}
	}
	stop := make(chan struct{})
	var once sync.Once
	stopAndRestore := func() {
		once.Do(func() {
			close(stop)
			restore()
		})
	}
	go func() {
		buf := make([]byte, 8)
		for {
			n, err := in.Read(buf)
			if err != nil || n == 0 {
				return
			}
			select {
			case <-stop:
				return
			default:
			}
			switch buf[0] {
			case 'o', 'O':
				if onOpen != nil {
					onOpen()
				}
			case 'q', 'Q', 3:
				stopAndRestore()
				if onQuit != nil {
					onQuit()
				}
				return
			}
		}
	}()
	return stopAndRestore
}
