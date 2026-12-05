//go:build !windows && !darwin

package platform

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"time"
)

var unixOpenCommand = "xdg-open"
var unixOpenStartupWait = 250 * time.Millisecond

// OpenFile opens a local file or folder with the desktop default handler via xdg-open.
func OpenFile(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	return launchUnixOpen(abs)
}

// RevealInFolder opens the parent folder containing path via xdg-open.
func RevealInFolder(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	return launchUnixOpen(filepath.Dir(abs))
}

func launchUnixOpen(target string) error {
	bin, err := exec.LookPath(unixOpenCommand)
	if err != nil {
		return fmt.Errorf("open %q: %w", target, err)
	}
	cmd := exec.Command(bin, target)
	ConfigureCmd(cmd)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open %q: %w", target, err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("open %q: %w", target, err)
		}
		return nil
	case <-time.After(unixOpenStartupWait):
		return nil
	}
}
