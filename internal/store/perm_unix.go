//go:build !windows

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// tighten sets the data directory to 0700 and the database files to 0600
// where they are looser, and returns the paths it changed.
func tighten(dir, file string) ([]string, error) {
	var changed []string
	targets := []struct {
		path string
		mode fs.FileMode
	}{{dir, 0o700}, {file, 0o600}, {file + "-wal", 0o600}, {file + "-shm", 0o600}}
	for _, t := range targets {
		st, err := os.Stat(t.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("check permissions of %s: %w", t.path, err)
		}
		if st.Mode().Perm()&^t.mode == 0 {
			continue
		}
		if err := os.Chmod(t.path, t.mode); err != nil {
			return nil, fmt.Errorf("restrict %s to %v: %w", t.path, t.mode, err)
		}
		changed = append(changed, t.path)
	}
	return changed, nil
}
