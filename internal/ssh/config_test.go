package ssh

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseSSHConfigWithIncludesAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	sshDir := filepath.Join(dir, ".ssh")
	confD := filepath.Join(sshDir, "conf.d")
	if err := os.MkdirAll(confD, 0o700); err != nil {
		t.Fatal(err)
	}
	incFile := filepath.Join(confD, "10-prod.conf")
	if err := os.WriteFile(incFile, []byte(`
Host prod-eu prod-* -invalid-flag-alias # Hetzner EU cluster
  HostName 198.51.100.10 # primary IP
  User deploy
  Port 2222 # custom SSH port
`), 0o600); err != nil {
		t.Fatal(err)
	}
	mainCfg := filepath.Join(sshDir, "config")
	if err := os.WriteFile(mainCfg, []byte(`
# comment
Include conf.d/*.conf # include drop-ins

Host prod-eu
  User ignored-second-value

Host "bastion"
  HostName=203.0.113.9
  User=ops#admin

Match host *
  User match-ignored
`), 0o600); err != nil {
		t.Fatal(err)
	}

	entries := ParseSSHConfig(ParseOptions{ConfigPath: "~/.ssh/config", Home: dir})
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %+v", entries)
	}
	if entries[0].Alias != "prod-eu" || entries[0].Hostname == nil || *entries[0].Hostname != "198.51.100.10" || *entries[0].User != "deploy" || *entries[0].Port != 2222 {
		t.Fatalf("unexpected first entry: %+v", entries[0])
	}
	if entries[1].Alias != "bastion" || entries[1].Hostname == nil || *entries[1].Hostname != "203.0.113.9" || *entries[1].User != "ops#admin" || entries[1].Port != nil {
		t.Fatalf("unexpected second entry: %+v", entries[1])
	}
}

func TestValidateTarget(t *testing.T) {
	for _, okTarget := range []string{"prod-eu", "root@198.51.100.10", "deploy@[2001:db8::1]"} {
		if got, err := ValidateSSHTarget(okTarget); err != nil || got != okTarget {
			t.Fatalf("ValidateSSHTarget(%q) = %q, %v", okTarget, got, err)
		}
	}
	for _, badTarget := range []string{"", "   ", "-oProxyCommand=evil", "host with space", "host;rm"} {
		if _, err := ValidateSSHTarget(badTarget); err == nil {
			t.Fatalf("ValidateSSHTarget(%q) should fail", badTarget)
		}
	}
}
