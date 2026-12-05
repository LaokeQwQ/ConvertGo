//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateExecutableChecksEffectiveExecutePermission(t *testing.T) {
	dir := t.TempDir()
	execPath := filepath.Join(dir, "ffmpeg-ok")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateExecutable(execPath); err != nil {
		t.Fatalf("owner-executable file rejected: %v", err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root bypasses non-owner X_OK checks")
	}
	otherExecOnly := filepath.Join(dir, "ffmpeg-other-only")
	if err := os.WriteFile(otherExecOnly, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(otherExecOnly, 0o601); err != nil {
		t.Fatal(err)
	}
	if err := validateExecutable(otherExecOnly); err == nil {
		t.Fatal("file with only other-execute bit (0601) was accepted for non-executable owner")
	}
}
