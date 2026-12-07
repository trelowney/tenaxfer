package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// writeJSON writes atomically (tmp + fsync + rename) so a crash/power loss never leaves a broken file.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return writeBytes(path, b)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// leftover from a crash exactly between the write and the rename
		if b2, err2 := os.ReadFile(path + ".tmp"); err2 == nil && json.Valid(b2) {
			return json.Unmarshal(b2, v)
		}
		return err
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type paths struct{ dir string }

func (p paths) queue() string      { return filepath.Join(p.dir, "queue.json") }
func (p paths) servers() string    { return filepath.Join(p.dir, "servers.json") }
func (p paths) settings() string   { return filepath.Join(p.dir, "settings.json") }
func (p paths) usage() string      { return filepath.Join(p.dir, "usage.json") }
func (p paths) knownHosts() string { return filepath.Join(p.dir, "known_hosts") }
