package ssh

import (
	"errors"
	"fmt"
	"strings"

	"github.com/havnr/havnr-cli/bootstrap"
)

// SocketPath is where havnr-core always serves its admin API on a managed server.
const SocketPath = bootstrap.SocketPath

func isSafeTargetString(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '_', c == '.', c == '@', c == '%', c == ':', c == '[', c == ']', c == '-':
		default:
			return false
		}
	}
	return true
}

// Target identifies a remote SSH server.
type Target struct {
	SSHTarget string
	SSHPort   int
}

func ValidateSSHTarget(raw string) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" || strings.HasPrefix(t, "-") || !isSafeTargetString(t) {
		return "", errors.New("SSH target must be a host alias or user@host")
	}
	return t, nil
}

func NewTarget(rawTarget string, sshPort int) (Target, error) {
	if sshPort < 0 || sshPort > 65535 {
		return Target{}, errors.New("SSH port must be between 1 and 65535")
	}
	t, err := ValidateSSHTarget(rawTarget)
	if err != nil {
		return Target{}, err
	}
	return Target{SSHTarget: t, SSHPort: sshPort}, nil
}

func (t Target) Label() string {
	if t.SSHPort > 0 {
		return fmt.Sprintf("%s:%d", t.SSHTarget, t.SSHPort)
	}
	return t.SSHTarget
}
