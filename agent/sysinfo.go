package main

import (
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	maxOSReleaseBytes = 64 << 10
	maxKernelBytes    = 4 << 10
)

// readFileLimited reads at most limit bytes from path, so a broken or replaced
// system file cannot make the agent allocate an unbounded buffer.
func readFileLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

// osReleaseName reads PRETTY_NAME from /etc/os-release. It is best-effort:
// containers, minimal distributions and Android may not have the file.
func osReleaseName() string {
	data, err := readFileLimited("/etc/os-release", maxOSReleaseBytes)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "PRETTY_NAME=") {
			continue
		}
		v := strings.TrimPrefix(line, "PRETTY_NAME=")
		v = strings.Trim(v, `"'`)
		return strings.TrimSpace(v)
	}
	return ""
}

func kernelRelease() string {
	if data, err := readFileLimited("/proc/sys/kernel/osrelease", maxKernelBytes); err == nil {
		if v := strings.TrimSpace(string(data)); v != "" {
			return v
		}
	}
	return runtime.GOOS
}
