//go:build unix

package main

import (
	"os"
	"syscall"
)

// fileOwner returns the numeric owner UID of a file from its Stat result.
func fileOwner(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return int(st.Uid), true
}
