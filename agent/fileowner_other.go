//go:build !unix

package main

import "os"

// fileOwner is unavailable on non-Unix platforms, so ownership checks are
// skipped there (the agent only runs on Linux in practice).
func fileOwner(info os.FileInfo) (int, bool) {
	return 0, false
}
