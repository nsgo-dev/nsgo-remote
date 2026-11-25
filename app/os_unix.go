//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
)

// command runs line through the system's shell, in a process group of its
// own so kill stops what it started too.
func command(line string) (*exec.Cmd, error) {
	if strings.TrimSpace(line) == "" {
		return nil, errEmptyCommand
	}
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

func kill(cmd *exec.Cmd) { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// refusedErr reports a connection the other end refused.
func refusedErr(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
