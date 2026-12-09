//go:build unix

package ssh

import (
	"fmt"
	"os"
	"syscall"
)

func verifyControlDirOwnership(dir string, st os.FileInfo) error {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot verify ownership of SSH control socket directory: %s", dir)
	}
	wantUID := os.Getuid()
	if wantUID >= 0 && int(sys.Uid) != wantUID {
		return fmt.Errorf("unsafe SSH control socket directory %s: owned by uid %d (expected %d)", dir, sys.Uid, wantUID)
	}
	return nil
}
