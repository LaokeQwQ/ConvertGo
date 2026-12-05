//go:build darwin

package platform

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const darwinOpenTimeout = 10 * time.Second

// OpenFile opens a local file or folder with macOS LaunchServices.
func OpenFile(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	return runDarwinOpen(abs)
}

// RevealInFolder reveals a local file or folder in Finder.
func RevealInFolder(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	return runDarwinOpen("-R", abs)
}

func runDarwinOpen(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), darwinOpenTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "open", args...)
	ConfigureCmd(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("open failed: %s: %w", msg, err)
		}
		return fmt.Errorf("open failed: %w", err)
	}
	return nil
}
