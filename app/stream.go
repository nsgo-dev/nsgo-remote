package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// dialTimeout bounds dialing a TCP address.
	dialTimeout = 10 * time.Second
	// exitWait is how long a command has to exit once its standard input
	// closes, and how long an ended stream waits for the command's status.
	exitWait = 2 * time.Second
	// stderrTail is how much of a command's standard error is kept to
	// explain why it failed.
	stderrTail = 4 << 10
)

// stream is a connection's byte stream, which explains the errors of a
// session on it.
type stream interface {
	io.ReadWriteCloser
	// explain adds what the stream knows to err, a session's error: a
	// command's exit status and standard error.
	explain(err error) error
}

// openStream opens c's stream: it runs c's command or dials its address.
// Tests replace it.
var openStream = func(ctx context.Context, c Connection) (stream, error) {
	if c.Kind == KindTCP {
		return dialTCP(ctx, c.Address)
	}
	return runCommand(c.Command)
}

// dialError is a TCP address that could not be reached.
type dialError struct {
	Address string
	Err     error
}

func (e *dialError) Error() string { return "dialing " + e.Address + ": " + e.Err.Error() }
func (e *dialError) Unwrap() error { return e.Err }

type tcpStream struct{ net.Conn }

func (tcpStream) explain(err error) error { return err }

func dialTCP(ctx context.Context, address string) (stream, error) {
	d := net.Dialer{Timeout: dialTimeout}
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, &dialError{Address: address, Err: err}
	}
	if tc, ok := c.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	return tcpStream{c}, nil
}

// startError is a command that could not be started.
type startError struct{ Err error }

func (e *startError) Error() string { return "running the command: " + e.Err.Error() }
func (e *startError) Unwrap() error { return e.Err }

// exitError is a command that exited while its session needed it.
type exitError struct {
	// Code is the exit status, or -1 for a command a signal ended.
	Code int
	// Stderr is the end of what it wrote to standard error.
	Stderr string
	// Err is the session's error.
	Err error
}

func (e *exitError) Error() string {
	return fmt.Sprintf("the command exited with status %d: %v", e.Code, e.Err)
}
func (e *exitError) Unwrap() error { return e.Err }

// commandStream is a command's standard input and output.
type commandStream struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *tailBuffer
	exited chan struct{} // closed once the command has exited
	once   sync.Once
}

// runCommand starts line, a command line, with its standard input and
// output as the stream.
func runCommand(line string) (stream, error) {
	cmd, err := command(line)
	if err != nil {
		return nil, &startError{Err: err}
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, &startError{Err: err}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, &startError{Err: err}
	}
	s := &commandStream{cmd: cmd, stdin: inW, stdout: outR, stderr: &tailBuffer{max: stderrTail}, exited: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, s.stderr
	// A program the command started that keeps standard error open must not
	// hold the session's end.
	cmd.WaitDelay = exitWait
	err = cmd.Start()
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, &startError{Err: err}
	}
	go func() {
		cmd.Wait()
		close(s.exited)
	}()
	return s, nil
}

func (s *commandStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *commandStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Close closes the command's standard input, which ends a server on it,
// and stops the command if it has not exited after exitWait.
func (s *commandStream) Close() error {
	s.once.Do(func() {
		s.stdin.Close()
		select {
		case <-s.exited:
		case <-time.After(exitWait):
			kill(s.cmd)
			<-s.exited
		}
		s.stdout.Close()
	})
	return nil
}

// explain says how the command exited when it did so on its own, waiting a
// moment for it as its output ending comes first.
func (s *commandStream) explain(err error) error {
	if err == nil {
		return nil
	}
	select {
	case <-s.exited:
	case <-time.After(exitWait):
		return err
	}
	state := s.cmd.ProcessState
	if state == nil || state.Success() && s.stderr.String() == "" {
		return err
	}
	return &exitError{Code: state.ExitCode(), Stderr: s.stderr.String(), Err: err}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// String is what it kept, without surrounding space.
func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(bytes.ToValidUTF8(t.b, nil)))
}

// errEmptyCommand is a command line naming no program.
var errEmptyCommand = errors.New("the command is empty")
