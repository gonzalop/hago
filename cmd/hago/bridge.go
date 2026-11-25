package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gonzalop/hago/internal/httpapi"
)

func runBridge(args []string) error {
	fs := flag.NewFlagSet("bridge", flag.ContinueOnError)
	modeStr := fs.String("mode", "0600", "octal file mode for the UNIX socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: hago bridge [-mode 0600] unix:///path/to.sock host:port")
	}
	modeVal, err := strconv.ParseUint(*modeStr, 8, 32)
	if err != nil {
		return fmt.Errorf("invalid -mode %q: %w", *modeStr, err)
	}
	network, sockPath, err := httpapi.ParseListenAddr(fs.Arg(0))
	if err != nil {
		return err
	}
	if network != "unix" {
		return fmt.Errorf("bridge listen address must be a unix:// socket, got %q", fs.Arg(0))
	}
	target := fs.Arg(1)
	if _, _, err := net.SplitHostPort(target); err != nil {
		return fmt.Errorf("invalid tcp target %q: %w", target, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serveBridge(ctx, sockPath, os.FileMode(modeVal), target, nil)
}

func serveBridge(ctx context.Context, sockPath string, mode os.FileMode, target string, ready chan<- struct{}) error {
	if fi, err := os.Lstat(sockPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to remove non-socket file %q", sockPath)
		}
		if err := os.Remove(sockPath); err != nil {
			return fmt.Errorf("removing stale socket %q: %w", sockPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %q: %w", sockPath, err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %q: %w", sockPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()
	if err := os.Chmod(sockPath, mode); err != nil {
		return fmt.Errorf("chmod %q: %w", sockPath, err)
	}

	slog.Info("bridge listening", "unix", sockPath, "target", target)
	if ready != nil {
		close(ready)
	}

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
	for {
		clientConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			slog.Warn("bridge accept error", "err", err)
			continue
		}
		wg.Go(func() {
			bridgeConn(ctx, clientConn, target)
		})
	}
	wg.Wait()
	return nil
}

func bridgeConn(ctx context.Context, clientConn net.Conn, target string) {
	defer clientConn.Close()

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var d net.Dialer
	upstreamConn, err := d.DialContext(dialCtx, "tcp", target)
	if err != nil {
		slog.Warn("bridge dial failed", "target", target, "err", err)
		return
	}
	defer upstreamConn.Close()

	stop := context.AfterFunc(ctx, func() {
		_ = clientConn.Close()
		_ = upstreamConn.Close()
	})
	defer stop()

	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go copyHalf(upstreamConn, clientConn)
	go copyHalf(clientConn, upstreamConn)
	<-done
	<-done
}
