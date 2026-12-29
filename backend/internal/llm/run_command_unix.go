//go:build unix

package llm

import (
	"os/exec"
	"syscall"
)

// killWholeGroup makes cancelling cmd also kill what it started: killing only
// bash would leave e.g. a running `sleep` or test server behind.
func killWholeGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
