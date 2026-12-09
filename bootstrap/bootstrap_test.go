package bootstrap

import (
	"os/exec"
	"strings"
	"testing"
)

func TestProvisionScript(t *testing.T) {
	prov := ProvisionScript(false)
	for _, want := range []string{
		SocketPath,
		"IMAGE='" + DefaultCoreImage + "'",
		"FORCE_RECREATE=0",
		"havnr-core is running",
	} {
		if !strings.Contains(prov, want) {
			t.Fatalf("ProvisionScript missing %q:\n%s", want, prov)
		}
	}
	if !strings.Contains(ProvisionScript(true), "FORCE_RECREATE=1") {
		t.Fatal("forceRecreate not applied")
	}

	if _, err := exec.LookPath("sh"); err == nil {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(prov)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("provision script failed sh -n syntax check: %v\n%s", err, string(out))
		}
	}
}
