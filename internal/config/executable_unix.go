//go:build !windows

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const unixExecuteOK = 1

func validateExecutable(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("path must name a regular executable file")
	}
	if err := syscall.Access(path, unixExecuteOK); err != nil && !errors.Is(err, syscall.ENOSYS) {
		return fmt.Errorf("path is not executable: %w", err)
	}
	return nil
}
