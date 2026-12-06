package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getBinaryType = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetBinaryTypeW")

func validateExecutable(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		// Windows App Execution Aliases (IO_REPARSE_TAG_APPEXECLINK) may fail
		// os.Stat with ERROR_CANT_ACCESS_FILE while os.Lstat succeeds.
		linfo, lerr := os.Lstat(path)
		if lerr != nil {
			return err
		}
		info = linfo
	}
	if info.IsDir() {
		return fmt.Errorf("path must name an executable file, not a directory")
	}
	isRegular := info.Mode().IsRegular()
	isReparse := info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0
	if !isRegular && !isReparse {
		return fmt.Errorf("path must name a regular executable file")
	}
	if err := checkWindowsBinaryType(path); err == nil {
		return nil
	} else {
		ext := strings.ToLower(filepath.Ext(path))
		if isReparse && isWindowsExecutableExt(ext) {
			return nil
		}
		if isRegular && (ext == ".cmd" || ext == ".bat") {
			return nil
		}
		return err
	}
}

func isWindowsExecutableExt(ext string) bool {
	switch ext {
	case ".exe", ".cmd", ".bat", ".com":
		return true
	default:
		return false
	}
}

func checkWindowsBinaryType(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := getBinaryType.Find(); err != nil {
		return err
	}
	var kind uint32
	result, _, callErr := getBinaryType.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&kind)))
	runtime.KeepAlive(name)
	if result == 0 {
		return fmt.Errorf("file is not a Windows executable: %v", callErr)
	}
	return nil
}
