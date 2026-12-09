// Package ssh implements ~/.ssh/config parsing, ControlMaster Unix-socket tunnels and havnr-core container provisioning.
package ssh

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const maxIncludeDepth = 16

func splitKeyEq(s string) (key, rest string, ok bool) {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return "", "", false
	}
	k := strings.TrimSpace(s[:eq])
	if k == "" {
		return "", "", false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return "", "", false
		}
	}
	return k, strings.TrimSpace(s[eq+1:]), true
}

func expandTilde(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

// TokenizeLine splits an ssh_config line into tokens honoring double quotes and Key=Value syntax.
func TokenizeLine(line string) []string {
	s := strings.TrimSpace(line)
	if s == "" {
		return nil
	}
	if k, rest, ok := splitKeyEq(s); ok {
		s = k + " " + rest
	}
	var out []string
	var cur strings.Builder
	quoted := false
	has := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !quoted && !has && c == '#' {
			break
		}
		if c == '"' {
			quoted = !quoted
			has = true
			continue
		}
		if !quoted && (c == ' ' || c == '\t') {
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
			continue
		}
		cur.WriteByte(c)
		has = true
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

func isHostPattern(alias string) bool {
	return strings.ContainsAny(alias, "*?!")
}

func expandInclude(pattern, baseDir, home string) []string {
	pat := expandTilde(pattern, home)
	if !filepath.IsAbs(pat) {
		pat = filepath.Join(baseDir, pat)
	}
	if !strings.ContainsAny(pat, "*?[") {
		if st, err := os.Stat(pat); err == nil && !st.IsDir() {
			return []string{pat}
		}
		return nil
	}
	matches, err := filepath.Glob(pat)
	if err != nil {
		return nil
	}
	var files []string
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && !st.IsDir() {
			files = append(files, m)
		}
	}
	sort.Strings(files)
	return files
}

type ParseOptions struct {
	ConfigPath string
	Home       string
}

// ParseSSHConfig parses ~/.ssh/config (and recursive Include directives) into concrete host aliases.
func ParseSSHConfig(opts ParseOptions) []SshHostEntry {
	home := opts.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	configPath := opts.ConfigPath
	if configPath == "" {
		configPath = filepath.Join(home, ".ssh", "config")
	} else {
		configPath = expandTilde(configPath, home)
	}
	sshDir := filepath.Join(home, ".ssh")
	absMain, _ := filepath.Abs(configPath)

	var order []string
	hosts := map[string]*SshHostEntry{}
	visiting := map[string]bool{}

	var parseFile func(file string, depth int, inherited []*SshHostEntry)
	parseFile = func(file string, depth int, inherited []*SshHostEntry) {
		if depth > maxIncludeDepth {
			return
		}
		abs, err := filepath.Abs(file)
		if err != nil || visiting[abs] {
			return
		}
		st, err := os.Stat(abs)
		if err != nil || st.IsDir() {
			return
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			return
		}
		visiting[abs] = true
		defer delete(visiting, abs)

		current := inherited
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for _, rawLine := range lines {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			tokens := TokenizeLine(line)
			if len(tokens) == 0 {
				continue
			}
			key := strings.ToLower(tokens[0])
			args := tokens[1:]
			switch key {
			case "host":
				current = nil
				for _, alias := range args {
					if isHostPattern(alias) {
						continue
					}
					if _, err := ValidateSSHTarget(alias); err != nil {
						continue
					}
					e, ok := hosts[alias]
					if !ok {
						e = &SshHostEntry{Alias: alias}
						hosts[alias] = e
						order = append(order, alias)
					}
					current = append(current, e)
				}
			case "match":
				current = nil
			case "include":
				base := filepath.Dir(abs)
				if strings.HasPrefix(abs, sshDir+string(filepath.Separator)) || abs == absMain {
					base = sshDir
				}
				for _, pat := range args {
					for _, inc := range expandInclude(pat, base, home) {
						parseFile(inc, depth+1, current)
					}
				}
			default:
				if len(current) == 0 || len(args) == 0 {
					continue
				}
				val := args[0]
				for _, e := range current {
					switch key {
					case "hostname":
						if e.Hostname == nil {
							v := val
							e.Hostname = &v
						}
					case "user":
						if e.User == nil {
							v := val
							e.User = &v
						}
					case "port":
						if e.Port == nil {
							if n, err := strconv.Atoi(val); err == nil && n > 0 && n < 65536 {
								nCopy := n
								e.Port = &nCopy
							}
						}
					}
				}
			}
		}
	}

	parseFile(configPath, 0, nil)
	out := make([]SshHostEntry, 0, len(order))
	for _, alias := range order {
		out = append(out, *hosts[alias])
	}
	return out
}
