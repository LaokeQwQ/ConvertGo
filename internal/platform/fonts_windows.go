package platform

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var fontGDI = windows.NewLazySystemDLL("gdi32.dll")
var fontUser = windows.NewLazySystemDLL("user32.dll")
var localeKernel = windows.NewLazySystemDLL("kernel32.dll")
var fontNTDLL = windows.NewLazySystemDLL("ntdll.dll")
var rtlMoveMemory = fontNTDLL.NewProc("RtlMoveMemory")

var (
	fontEnumMu      sync.Mutex
	fontEnumNext    uintptr
	fontEnumTargets = make(map[uintptr]*[]string)
)

func registerFontEnumTarget(families *[]string) uintptr {
	fontEnumMu.Lock()
	defer fontEnumMu.Unlock()
	for {
		fontEnumNext++
		if fontEnumNext == 0 {
			fontEnumNext = 1
		}
		if _, exists := fontEnumTargets[fontEnumNext]; !exists {
			fontEnumTargets[fontEnumNext] = families
			return fontEnumNext
		}
	}
}

func unregisterFontEnumTarget(handle uintptr) {
	fontEnumMu.Lock()
	delete(fontEnumTargets, handle)
	fontEnumMu.Unlock()
}

var fontEnumCallback = windows.NewCallback(func(font, metrics, fontType, parameter uintptr) uintptr {
	if font == 0 {
		return 1
	}
	var value logFont
	_, _, _ = rtlMoveMemory.Call(uintptr(unsafe.Pointer(&value)), font, unsafe.Sizeof(value))
	runtime.KeepAlive(&value)

	fontEnumMu.Lock()
	families := fontEnumTargets[parameter]
	if families != nil {
		*families = append(*families, windows.UTF16ToString(value.FaceName[:]))
	}
	fontEnumMu.Unlock()
	return 1
})

type logFont struct {
	Height         int32
	Width          int32
	Escapement     int32
	Orientation    int32
	Weight         int32
	Italic         byte
	Underline      byte
	StrikeOut      byte
	CharSet        byte
	OutPrecision   byte
	ClipPrecision  byte
	Quality        byte
	PitchAndFamily byte
	FaceName       [32]uint16
}

func SystemLocale() string {
	proc := localeKernel.NewProc("GetUserDefaultLocaleName")
	if proc.Find() != nil {
		return environmentLocale()
	}
	var name [85]uint16
	result, _, _ := proc.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	if result == 0 {
		return environmentLocale()
	}
	return windows.UTF16ToString(name[:])
}

func ListFonts() ([]string, error) {
	getDC := fontUser.NewProc("GetDC")
	releaseDC := fontUser.NewProc("ReleaseDC")
	enumerate := fontGDI.NewProc("EnumFontFamiliesExW")
	for _, proc := range []*windows.LazyProc{getDC, releaseDC, enumerate, rtlMoveMemory} {
		if err := proc.Find(); err != nil {
			return fontCatalog(nil, err)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, callErr := getDC.Call(0)
	if dc == 0 {
		return fontCatalog(nil, fmt.Errorf("GetDC failed: %v", callErr))
	}
	defer releaseDC.Call(0, dc)
	families := make([]string, 0, 128)
	handle := registerFontEnumTarget(&families)
	defer unregisterFontEnumTarget(handle)
	query := logFont{CharSet: 1}
	enumerate.Call(dc, uintptr(unsafe.Pointer(&query)), fontEnumCallback, handle, 0)
	runtime.KeepAlive(&query)
	return fontCatalog(families, nil)
}
