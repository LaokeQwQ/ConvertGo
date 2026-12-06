//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// ConfigureCmd places a subprocess into its own process group so context
// cancellation terminates the entire process tree instead of leaving orphan
// descendants holding pipes open.
func ConfigureCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			if cmd.Process == nil || cmd.Process.Pid <= 0 {
				return nil
			}
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 3 * time.Second
	}
}
