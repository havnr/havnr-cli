//go:build !unix

package ssh

import "os"

func verifyControlDirOwnership(_ string, _ os.FileInfo) error {
	return nil
}
