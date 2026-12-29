//go:build !unix

package cli

import "os"

func fileMode() os.FileMode { return 0o666 }
