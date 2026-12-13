package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

const (
	startupRefreshTimeout = 10 * time.Second
	shutdownTimeout       = 45 * time.Second
	readHeaderTimeout     = 30 * time.Second
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(buildVersion()) //nolint:forbidigo // version subcommand prints to stdout.

		return
	}

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "kapi: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var configFiles []string

	flags := pflag.NewFlagSet("kapi", pflag.ContinueOnError)
	flags.StringArrayVar(&configFiles, "config", nil, "YAML config file path (repeatable)")
	flags.String("proxy-listen", ":8080", "Address for inference proxy listener")
	flags.String("admin-listen", ":9090", "Address for control UI and Prometheus /metrics listener")
	flags.String("state-file", "state.yaml", "Path to persistent runtime state file")

	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}

		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load(configFiles, flags)
	if err != nil {
		return err
	}

	engine, err := policy.New(cfg, cfg.StateFile, time.Now)
	if err != nil {
		return err
	}

	reg := prometheus.NewRegistry()
	col := metrics.New(engine, reg)

	proxySrv, err := proxy.New(cfg, engine, col, logger)
	if err != nil {
		return err
	}

	ver := buildVersion()
	adminSrv, err := admin.New(engine, proxySrv, reg, logger)
	if err != nil {
		return err
	}
	adminSrv.SetMeta(admin.Meta{
		Version:      ver,
		UpstreamURL:  cfg.Upstream.URL,
		DashboardURL: cfg.UI.DashboardURL,
		ProxyURL:     cfg.UI.ProxyURL,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Best-effort initial model discovery on startup.
	initCtx, initCancel := context.WithTimeout(ctx, startupRefreshTimeout)
	if ids, refreshErr := proxySrv.RefreshModels(initCtx); refreshErr != nil {
		logger.Warn("initial model discovery failed", "error", refreshErr)
	} else {
		logger.Info("discovered upstream models", "count", len(ids))
	}
	initCancel()

	proxyHTTP := &http.Server{
		Addr:              cfg.ProxyListen,
		Handler:           proxySrv.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	adminHTTP := &http.Server{
		Addr:              cfg.AdminListen,
		Handler:           adminSrv.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	g, gCtx := errgroup.WithContext(ctx)

	g.Go(func() error {
		logger.Info("starting proxy listener", "version", ver, "addr", cfg.ProxyListen, "upstream", cfg.Upstream.URL)
		if err := proxyHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}

		return nil
	})

	g.Go(func() error {
		logger.Info("starting admin listener", "addr", cfg.AdminListen)
		if err := adminHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}

		return nil
	})

	g.Go(func() error {
		<-gCtx.Done()
		logger.Info("shutting down listeners", "timeout", shutdownTimeout.String())

		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		var sg errgroup.Group
		sg.Go(func() error {
			if err := proxyHTTP.Shutdown(shutCtx); err != nil {
				logger.Warn("proxy graceful shutdown failed, closing listener", "error", err)
				_ = proxyHTTP.Close()
			}

			return nil
		})
		sg.Go(func() error {
			if err := adminHTTP.Shutdown(shutCtx); err != nil {
				logger.Warn("admin graceful shutdown failed, closing listener", "error", err)
				_ = adminHTTP.Close()
			}

			return nil
		})

		return sg.Wait()
	})

	return g.Wait()
}
