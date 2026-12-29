//go:build !unix

package llm

import "os/exec"

// killWholeGroup: no process groups here; WaitDelay still bounds the wait.
func killWholeGroup(*exec.Cmd) {}
