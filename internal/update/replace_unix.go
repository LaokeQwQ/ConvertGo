//go:build !windows

package update

import (
	"os"
	"path/filepath"
)

func replaceUpdateFile(src, dst string) error {
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(dst)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}
