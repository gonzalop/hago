package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
)

// runServe starts hago on a config dir and runs until SIGINT or SIGTERM.
func runServe(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	demo := fs.Bool("demo", false, "add the demo entities (platform hago_demo)")
	frontendDir := fs.String("frontend-dir", "", "serve this hass_frontend directory instead of the embedded frontend")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: hago run [-demo] [-frontend-dir dir] <config dir>")
	}
	level := new(slog.LevelVar) // INFO
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	o := bootstrap.Options{ConfigDir: fs.Arg(0), Log: log, LogLevel: level, HTTP: true, FrontendDir: *frontendDir}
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
	<-ctx.Done()
	stop()
	log.Info("Stopping")
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	in.Stop(stopCtx)
	return nil
}
