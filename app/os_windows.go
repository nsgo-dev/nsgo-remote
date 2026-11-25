package main

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
)

// createNoWindow keeps a console program, such as ssh, from opening a
// console window of its own.
const createNoWindow = 0x08000000

// command runs the program line names first, quoted or not, giving it line
// as its command line to parse as Windows programs do.
func command(line string) (*exec.Cmd, error) {
	line = strings.TrimSpace(line)
	name := program(line)
	if name == "" {
		return nil, errEmptyCommand
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line, CreationFlags: createNoWindow, HideWindow: true}
	return cmd, nil
}

// program is the first word of line, without the quotes around it.
func program(line string) string {
	if rest, ok := strings.CutPrefix(line, `"`); ok {
		name, _, _ := strings.Cut(rest, `"`)
		return name
	}
	name, _, _ := strings.Cut(line, " ")
	name, _, _ = strings.Cut(name, "\t")
	return name
}

func kill(cmd *exec.Cmd) { cmd.Process.Kill() }

// wsaeConnRefused is Winsock's WSAECONNREFUSED.
const wsaeConnRefused = syscall.Errno(10061)

// refusedErr reports a connection the other end refused.
func refusedErr(err error) bool {
	return errors.Is(err, wsaeConnRefused) || errors.Is(err, syscall.ECONNREFUSED)
}
