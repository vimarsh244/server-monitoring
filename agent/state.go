package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// maxStateBytes bounds how much a corrupt or replaced state file can make the
// agent read into memory. A legitimate state file is a few hundred bytes.
const maxStateBytes = 64 << 10

// State is persisted after enrollment. It holds the per-device token the hub
// issues; the single-use enrollment key is only needed for the first contact.
type State struct {
	HubURL   string `json:"hub_url"`
	DeviceID string `json:"device_id"`
	Token    string `json:"device_token"`
	Name     string `json:"name"`
}

// stateOwnerAllowed reports whether a state file owner is acceptable. The
// state holds the device bearer token, so it must belong to the user running
// the agent and nobody else.
func stateOwnerAllowed(uid, euid int) bool {
	return uid == euid
}

func loadState(path string) (*State, error) {
	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Never follow a symlink for the credential state: the path could be
	// swapped to point at another file (for example in a shared directory).
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("state file %s is a symlink; refusing to follow it", path)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("state file %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Validate the opened file descriptor rather than the path that was
	// lstat'ed above, so swapping the path between the check and the read
	// cannot bypass the type, permission, ownership or size checks.
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("state file %s is not a regular file; remove it and restart the agent to enroll again", path)
	}
	if !os.SameFile(linfo, info) {
		return nil, fmt.Errorf("state file %s changed while it was being opened", path)
	}
	// The state file holds the device bearer token. It must never be readable
	// by other users.
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("state file %s has overly open permissions (%04o); run: chmod 600 %s", path, perm, path)
	}
	if uid, ok := fileOwner(info); ok && !stateOwnerAllowed(uid, os.Geteuid()) {
		return nil, fmt.Errorf("state file %s is owned by uid %d; it must be owned by the agent user (uid %d); remove it and restart the agent to enroll again", path, uid, os.Geteuid())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateBytes {
		return nil, fmt.Errorf("state file %s is too large (limit %d bytes); remove it and restart the agent to enroll again", path, maxStateBytes)
	}
	st, err := decodeState(data)
	if err != nil {
		return nil, fmt.Errorf("state file %s is corrupt: %w", path, err)
	}
	if st.DeviceID == "" || st.Token == "" || st.HubURL == "" {
		return nil, fmt.Errorf("state file %s is incomplete; remove it and restart the agent to enroll again", path)
	}
	return &st, nil
}

func saveState(path string, st State) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data := encodeState(st)
	tmp, err := os.CreateTemp(dir, ".agent-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
