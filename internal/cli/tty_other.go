//go:build !linux && !darwin

package cli

import "errors"

func IsTTY(_ int) bool {
	return false
}

func enableRaw(_ int) (func(), error) {
	return nil, errors.New("raw terminal mode not supported")
}
