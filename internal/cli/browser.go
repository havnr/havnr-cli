package cli

import (
	"os/exec"
	"runtime"
)

// OpenBrowser launches the system default browser in the background without blocking.
func OpenBrowser(urlStr string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", urlStr)
	case "linux":
		cmd = exec.Command("xdg-open", urlStr)
	default:
		return nil
	}
	return cmd.Start()
}
