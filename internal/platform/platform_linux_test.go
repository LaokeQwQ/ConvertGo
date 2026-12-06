package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLinuxLocaleEnvironmentPrecedence(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LC_MESSAGES", "en_US.UTF-8")
	t.Setenv("LANGUAGE", "en_GB:en:fr_FR")
	t.Setenv("LANG", "fr_FR.UTF-8")
	if got := SystemLocale(); got != "zh_CN.UTF-8" {
		t.Fatalf("LC_ALL lost: %q", got)
	}
	t.Setenv("LC_ALL", "")
	if got := SystemLocale(); got != "en_US.UTF-8" {
		t.Fatalf("LC_MESSAGES lost: %q", got)
	}
	t.Setenv("LC_MESSAGES", "")
	if got := SystemLocale(); got != "en_GB" {
		t.Fatalf("LANGUAGE lost: %q", got)
	}
	t.Setenv("LANGUAGE", ":zh_TW:en")
	if got := SystemLocale(); got != "zh_TW" {
		t.Fatalf("LANGUAGE leading colon lost: %q", got)
	}
	t.Setenv("LANGUAGE", "")
	if got := SystemLocale(); got != "fr_FR.UTF-8" {
		t.Fatalf("LANG lost: %q", got)
	}
}

func TestLinuxMissingFontconfigReturnsSystemFontWithError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got, err := ListFonts()
	if err == nil || !reflect.DeepEqual(got, []string{DefaultFontFamily()}) {
		t.Fatalf("fonts=%v err=%v", got, err)
	}
}

func TestLinuxUnavailableLogindReportsInactive(t *testing.T) {
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+t.TempDir()+"/missing-bus")
	release, err := InhibitSleep(context.Background())
	if release != nil || err == nil || !strings.Contains(err.Error(), "sleep inhibition inactive") {
		t.Fatalf("release=%v err=%v", release != nil, err)
	}
}

func TestLinuxWrapInhibitorFDRejectsNegativeAndSetsCloseOnExec(t *testing.T) {
	if release, err := wrapInhibitorFD(context.Background(), -1); release != nil || err == nil {
		t.Fatalf("negative FD accepted: release=%v err=%v", release != nil, err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	// syscall.Dup clears FD_CLOEXEC on the duplicated descriptor, mimicking godbus ReadMsgUnix.
	rawFD, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	flagsBefore, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(rawFD), syscall.F_GETFD, 0)
	if errno != 0 {
		_ = syscall.Close(rawFD)
		t.Fatalf("F_GETFD before: %v", errno)
	}
	if flagsBefore&syscall.FD_CLOEXEC != 0 {
		_ = syscall.Close(rawFD)
		t.Fatal("expected dup FD to start without FD_CLOEXEC")
	}

	release, err := wrapInhibitorFD(context.Background(), rawFD)
	if err != nil {
		t.Fatalf("wrapInhibitorFD failed: %v", err)
	}
	defer release()

	flagsAfter, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(rawFD), syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatalf("F_GETFD after: %v", errno)
	}
	if flagsAfter&syscall.FD_CLOEXEC == 0 {
		t.Fatal("FD_CLOEXEC was not set on inhibitor descriptor")
	}

	// Verify a spawned child process does not inherit the inhibitor descriptor.
	checkCmd := exec.Command("sh", "-c", fmt.Sprintf("test ! -e /proc/self/fd/%d", rawFD))
	if out, err := checkCmd.CombinedOutput(); err != nil {
		t.Fatalf("child process inherited inhibitor FD %d: %v (%s)", rawFD, err, out)
	}

	release()
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(rawFD), syscall.F_GETFD, 0); errno != syscall.EBADF {
		t.Fatalf("expected closed FD (EBADF) after release, got errno=%v", errno)
	}
}

func TestConfigureCmdKillsProcessGroup(t *testing.T) {
	ConfigureCmd(nil)

	plain := exec.Command("true")
	ConfigureCmd(plain)
	if plain.Cancel != nil {
		t.Fatal("ConfigureCmd set Cancel on command without Context")
	}
	if err := plain.Run(); err != nil {
		t.Fatalf("plain command with ConfigureCmd failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
	ConfigureCmd(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		cancel()
		_ = cmd.Wait()
		t.Fatal("did not read grandchild PID")
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(scanner.Text()))
	if err != nil || grandchildPID <= 0 {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("invalid grandchild PID %q: %v", scanner.Text(), err)
	}

	cancel()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("ConfigureCmd cancellation hung waiting on grandchild holding stdout")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(grandchildPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
			t.Fatalf("grandchild PID %d survived process-group kill (err=%v)", grandchildPID, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOpenFileAndRevealInFolderUnix(t *testing.T) {
	dir := t.TempDir()
	sample := filepath.Join(dir, "video with space, #1%.mp4")
	if err := os.WriteFile(sample, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "opened.txt")
	fakeOK := filepath.Join(dir, "fake-xdg-open")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" >> %q\n", record)
	if err := os.WriteFile(fakeOK, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	origCmd := unixOpenCommand
	origWait := unixOpenStartupWait
	t.Cleanup(func() {
		unixOpenCommand = origCmd
		unixOpenStartupWait = origWait
	})
	unixOpenCommand = fakeOK
	unixOpenStartupWait = 250 * time.Millisecond

	if err := OpenFile(sample); err != nil {
		t.Fatalf("OpenFile failed: %v", err)
	}
	if err := RevealInFolder(sample); err != nil {
		t.Fatalf("RevealInFolder failed: %v", err)
	}
	logged, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	want := []string{sample, dir}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("opened args = %q, want %q", lines, want)
	}

	// Immediate non-zero exit must surface an error.
	fakeFail := filepath.Join(dir, "fake-xdg-open-fail")
	if err := os.WriteFile(fakeFail, []byte("#!/bin/sh\nexit 4\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	unixOpenCommand = fakeFail
	if err := OpenFile(sample); err == nil {
		t.Fatal("expected immediate xdg-open failure to return error")
	}

	// Long-lived launched app must return cleanly without blocking or killing the app.
	fakeSlow := filepath.Join(dir, "fake-xdg-open-slow")
	if err := os.WriteFile(fakeSlow, []byte("#!/bin/sh\nsleep 0.3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	unixOpenCommand = fakeSlow
	unixOpenStartupWait = 40 * time.Millisecond
	start := time.Now()
	if err := OpenFile(sample); err != nil {
		t.Fatalf("long-running xdg-open returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("OpenFile blocked too long on detached handler: %s", elapsed)
	}
}
