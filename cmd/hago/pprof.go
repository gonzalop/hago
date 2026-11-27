package main

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"time"
)

// startPprof starts a dedicated pprof + expvar HTTP server on addr
// (host:port, tcp://host:port, or unix:///path).
func startPprof(addr string, log *slog.Logger) (func(context.Context), error) {
	var (
		ln       net.Listener
		unixPath string
		err      error
	)
	switch {
	case strings.HasPrefix(addr, "unix://"):
		unixPath = strings.TrimPrefix(addr, "unix://")
		if unixPath == "" {
			return nil, fmt.Errorf("pprof listen address %q has empty unix path", addr)
		}
		if fi, statErr := os.Lstat(unixPath); statErr == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return nil, fmt.Errorf("pprof socket path %q exists and is not a socket", unixPath)
			}
			_ = os.Remove(unixPath)
		}
		ln, err = net.Listen("unix", unixPath)
		if err != nil {
			return nil, fmt.Errorf("listen pprof %s: %w", addr, err)
		}
		if err := os.Chmod(unixPath, 0o600); err != nil {
			_ = ln.Close()
			_ = os.Remove(unixPath)
			return nil, fmt.Errorf("chmod pprof socket %s: %w", unixPath, err)
		}
	default:
		tcpAddr := strings.TrimPrefix(addr, "tcp://")
		ln, err = net.Listen("tcp", tcpAddr)
		if err != nil {
			return nil, fmt.Errorf("listen pprof %s: %w", addr, err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle("/debug/vars", expvar.Handler())

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("pprof server failed", "error", err)
		}
	}()
	log.Info("pprof server listening", "addr", ln.Addr().String())

	return func(ctx context.Context) {
		_ = srv.Shutdown(ctx)
		if unixPath != "" {
			_ = os.Remove(unixPath)
		}
	}, nil
}
