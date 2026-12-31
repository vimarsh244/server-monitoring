package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// State is persisted after enrollment. It holds the per-device token the hub
// issues; the single-use enrollment key is only needed for the first contact.
type State struct {
	HubURL   string `json:"hub_url"`
	DeviceID string `json:"device_id"`
	Token    string `json:"device_token"`
	Name     string `json:"name"`
}

func loadState(path string) (*State, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The state file holds the device bearer token. It must never be readable
	// by other users.
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("state file %s has overly open permissions (%04o); run: chmod 600 %s", path, perm, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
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
