//go:build unix

package startup

import (
	"os/exec"
	"syscall"
)

// SetProcessGroup runs the program in its own process group so that a timeout also stops
// the children it started.
func SetProcessGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killProcessGroup(cmd *exec.Cmd) { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
