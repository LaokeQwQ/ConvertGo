package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func validateLocalPath(path string) (string, os.FileInfo, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", nil, errors.New("path must be nonempty and contain no NUL bytes")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve path %q: %w", path, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", nil, fmt.Errorf("path %q is unavailable: %w", abs, err)
	}
	return abs, info, nil
}
