package platform

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

func InhibitSleep(ctx context.Context) (func(), error) {
	if err := sleepContextError(ctx); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(callCtx))
	if err != nil {
		return nil, fmt.Errorf("sleep inhibition inactive: connect to system logind bus: %w", err)
	}
	defer conn.Close()
	var descriptor dbus.UnixFD
	err = conn.Object("org.freedesktop.login1", "/org/freedesktop/login1").CallWithContext(
		callCtx,
		"org.freedesktop.login1.Manager.Inhibit",
		0,
		"sleep",
		"ConvertGo",
		"Encoding media",
		"block",
	).Store(&descriptor)
	if err != nil {
		return nil, fmt.Errorf("sleep inhibition inactive: logind sleep inhibitor denied or unavailable: %w", err)
	}
	return wrapInhibitorFD(ctx, int(descriptor))
}

func wrapInhibitorFD(ctx context.Context, fd int) (func(), error) {
	if fd < 0 {
		return nil, fmt.Errorf("sleep inhibition inactive: logind returned an invalid inhibitor descriptor (%d)", fd)
	}
	syscall.CloseOnExec(fd)
	file := os.NewFile(uintptr(fd), "ConvertGo-logind-inhibitor")
	if file == nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("sleep inhibition inactive: logind returned an invalid inhibitor descriptor")
	}
	release := releaseOnCancel(ctx, func() { _ = file.Close() })
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
