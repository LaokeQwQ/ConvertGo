//go:build windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var shell32DLL = windows.NewLazySystemDLL("shell32.dll")

// OpenFile opens a local file or folder using Win32 ShellExecuteW so paths
// with spaces, commas, UTF-8 characters, #, or % work cleanly with no console flash.
func OpenFile(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	shellExecute := shell32DLL.NewProc("ShellExecuteW")
	if err := shellExecute.Find(); err != nil {
		return fmt.Errorf("open %q: ShellExecuteW unavailable: %w", abs, err)
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return err
	}
	dir, err := windows.UTF16PtrFromString(filepath.Dir(abs))
	if err != nil {
		return err
	}
	ret, _, callErr := shellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		uintptr(unsafe.Pointer(dir)),
		uintptr(windows.SW_SHOWNORMAL),
	)
	runtime.KeepAlive(verb)
	runtime.KeepAlive(file)
	runtime.KeepAlive(dir)
	if ret <= 32 {
		return fmt.Errorf("open %q: ShellExecuteW failed (code %d): %w", abs, ret, callErr)
	}
	return nil
}

// RevealInFolder opens Windows Explorer with the local path selected.
func RevealInFolder(path string) error {
	abs, _, err := validateLocalPath(path)
	if err != nil {
		return err
	}
	if strings.ContainsRune(abs, '"') {
		return fmt.Errorf("reveal %q: path contains unsupported quote character", abs)
	}
	if strings.HasSuffix(abs, `\`) {
		return OpenFile(abs)
	}
	explorer := "explorer.exe"
	if root := os.Getenv("SystemRoot"); root != "" {
		candidate := filepath.Join(root, "explorer.exe")
		if _, statErr := os.Stat(candidate); statErr == nil {
			explorer = candidate
		}
	}
	cmd := exec.Command(explorer)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
		CmdLine:    fmt.Sprintf(`explorer.exe /select,"%s"`, abs),
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("reveal %q: %w", abs, err)
	}
	_ = cmd.Process.Release()
	return nil
}
