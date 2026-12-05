//go:build windows

package platform

import (
	"os/exec"
	"syscall"
	"time"
)

const createNoWindow = 0x08000000

// ConfigureCmd configures a subprocess to run without flashing a Windows console
// window and bounds pipe teardown after exit or cancellation.
func ConfigureCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 3 * time.Second
	}
}
