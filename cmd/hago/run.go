package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/backup"
	"github.com/gonzalop/hago/internal/config"
)

func envBool(name string) bool {
	v := strings.TrimSpace(os.Getenv(name))
	return v == "1" || strings.EqualFold(v, "true")
}

// runServe starts hago on a config dir and runs until SIGINT or SIGTERM.
func runServe(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	demo := fs.Bool("demo", false, "add the demo entities (platform hago_demo)")
	frontendDir := fs.String("frontend-dir", "", "serve this hass_frontend directory instead of the embedded frontend")
	listen := fs.String("listen", strings.TrimSpace(os.Getenv("HAGO_LISTEN")), "override HTTP listen address: unix:///path, tcp://host:port, or host:port (or HAGO_LISTEN)")
	listenModeStr := fs.String("listen-mode", strings.TrimSpace(os.Getenv("HAGO_LISTEN_MODE")), "octal file mode for unix:// listen socket, default 0660 (or HAGO_LISTEN_MODE)")
	mobileAppPush := fs.Bool("mobile-app-push", envBool("HAGO_MOBILE_APP_PUSH"), "allow outbound mobile_app cloud push relay HTTP requests (or HAGO_MOBILE_APP_PUSH=1)")
	pprofAddr := fs.String("pprof", strings.TrimSpace(os.Getenv("HAGO_PPROF")), "serve net/http/pprof and expvar on host:port, tcp://host:port, or unix:///path (or HAGO_PPROF)")
	updateCheck := fs.Bool("update-check", envBool("HAGO_UPDATE_CHECK"), "check for new hago releases (or HAGO_UPDATE_CHECK=1)")
	updateApply := fs.Bool("update-apply", envBool("HAGO_UPDATE_APPLY"), "allow self-update binary replacement when writable under systemd (or HAGO_UPDATE_APPLY=1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: hago run [-demo] [-frontend-dir dir] [-listen addr] [-listen-mode octal] [-mobile-app-push] [-pprof addr] [-update-check] [-update-apply] <config dir>")
	}
	var listenMode os.FileMode
	if *listenModeStr != "" {
		m, err := strconv.ParseUint(*listenModeStr, 8, 32)
		if err != nil {
			return fmt.Errorf("invalid -listen-mode %q: %w", *listenModeStr, err)
		}
		listenMode = os.FileMode(m)
	}
	level := new(slog.LevelVar) // INFO
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	var stopPprof func(context.Context)
	if *pprofAddr != "" {
		var err error
		stopPprof, err = startPprof(*pprofAddr, log)
		if err != nil {
			return err
		}
		defer func() {
			if stopPprof != nil {
				c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				stopPprof(c)
			}
		}()
	}
	if restored, err := backup.ApplyPendingRestore(fs.Arg(0), compat.HAVersion); err != nil {
		log.Error("Pending backup restore failed", "error", err)
	} else if restored {
		log.Info("Restored pending backup before startup", "config_dir", fs.Arg(0))
	}
	if created, err := config.EnsureExists(fs.Arg(0), compat.HAVersion); err != nil {
		return err
	} else if created {
		log.Info("Created default configuration", "config_dir", fs.Arg(0))
	}
	o := bootstrap.Options{
		ConfigDir:      fs.Arg(0),
		Log:            log,
		LogLevel:       level,
		HTTP:           true,
		HTTPListen:     *listen,
		HTTPListenMode: listenMode,
		FrontendDir:    *frontendDir,
		Recorder:       true,
		MobileAppPush:  *mobileAppPush,
		HagoVersion:    Version,
		BuildDate:      BuildDate,
		UpdateCheck:    *updateCheck,
		UpdateApply:    *updateApply,
	}
	if *demo {
		o.Setup = setupDemo
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	in, err := bootstrap.Start(o)
	if err != nil {
		return err
	}
	log.Info("Home Assistant compatible core started", "config_dir", fs.Arg(0), "location", in.Config.LocationName(),
		"time_zone", in.Config.TimeZone(), "entities", len(in.Hass.States.All()))
	restart := false
	select {
	case <-ctx.Done():
	case restart = <-in.StopRequested():
	}
	stop()
	log.Info("Stopping")
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	in.Stop(stopCtx)
	if stopPprof != nil {
		stopPprof(stopCtx)
		stopPprof = nil
	}
	if restart {
		// Like HA's try_to_restart: run the same command again in this
		// process.
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		log.Info("Restarting")
		return syscall.Exec(exe, os.Args, os.Environ())
	}
	return nil
}
