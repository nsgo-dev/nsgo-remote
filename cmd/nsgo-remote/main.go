// Command nsgo-remote is the NSGo Remote server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/server"
)

const usage = "usage: nsgo-remote serve (--stdio | --listen ADDR)"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run runs the command with args until ctx is done and returns its exit
// code. Standard output carries only the stream, so every log goes to
// stderr.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	stdio := flags.Bool("stdio", false, "")
	listen := flags.String("listen", "", "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 || *stdio == (*listen != "") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	logger := log.New(stderr, "nsgo-remote: ", 0)
	srv, err := newServer(logger)
	if err != nil {
		logger.Print(err)
		return 1
	}
	if *stdio {
		err = srv.Serve(ctx, &stdioStream{stdin, stdout})
	} else {
		err = serveListen(ctx, srv, *listen, logger)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Print(err)
		return 1
	}
	return 0
}

// newServer returns a server on this system's backends, its displays
// following views through the journal after restoring any left behind.
func newServer(logger *log.Logger) (*server.Server, error) {
	cfg, modes, err := platform()
	if err != nil {
		return nil, err
	}
	path, err := display.Path()
	if err != nil {
		return nil, err
	}
	journal := display.NewJournal(path, modes)
	if err := journal.Restore(); err != nil {
		logger.Printf("restoring the modes an earlier server left: %v", err)
	}
	cfg.Display = journal
	return server.New(cfg), nil
}

// serveListen serves the connections to addr, on 127.0.0.1 unless addr
// names a host, until ctx is done; the server refuses all but one at a time.
func serveListen(ctx context.Context, srv *server.Server, addr string, logger *log.Logger) error {
	l, err := net.Listen("tcp", listenAddr(addr))
	if err != nil {
		return err
	}
	logger.Printf("listening on %s", l.Addr())
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	var sessions sync.WaitGroup
	defer sessions.Wait()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		sessions.Go(func() {
			from := c.RemoteAddr()
			if err := srv.Serve(ctx, c); errors.Is(err, server.ErrBusy) {
				logger.Printf("refused %s: %v", from, err)
			} else if err != nil && !errors.Is(err, context.Canceled) {
				logger.Printf("session with %s: %v", from, err)
			} else {
				logger.Printf("session with %s ended", from)
			}
		})
	}
}

// listenAddr puts addr, a port or a host and port, on 127.0.0.1 unless it
// names a host.
func listenAddr(addr string) string {
	if !strings.Contains(addr, ":") {
		return net.JoinHostPort("127.0.0.1", addr)
	}
	if host, port, err := net.SplitHostPort(addr); err == nil && host == "" {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return addr
}

// stdioStream is the stream on standard input and output.
type stdioStream struct {
	io.Reader
	io.Writer
}

func (s *stdioStream) Close() error {
	var errs []error
	for _, c := range []any{s.Reader, s.Writer} {
		if c, ok := c.(io.Closer); ok {
			errs = append(errs, c.Close())
		}
	}
	return errors.Join(errs...)
}
