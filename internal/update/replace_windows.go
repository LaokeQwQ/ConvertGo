//go:build windows

package update

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func replaceUpdateFile(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	if err == nil {
		return nil
	}
	if info, statErr := os.Stat(dst); statErr == nil && info.Mode().IsRegular() {
		_ = os.Chmod(dst, 0o600)
		if retryErr := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); retryErr == nil {
			return nil
		}
		if removeErr := os.Remove(dst); removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			return os.Rename(src, dst)
		}
	}
	return err
}
