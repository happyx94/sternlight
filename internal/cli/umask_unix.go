//go:build unix

package cli

import (
	"os"
	"syscall"
)

// fileMode is what a newly created file would get under the current umask.
func fileMode() os.FileMode {
	m := syscall.Umask(0)
	syscall.Umask(m)
	return os.FileMode(0o666 &^ m)
}
