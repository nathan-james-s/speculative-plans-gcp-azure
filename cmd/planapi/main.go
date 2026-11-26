// Command planapi is the Plan API service.
//
// With SPECPLAN_HOST=memory it runs on a laptop with in-memory stores and no cloud
// (`make dev`). With no trusted issuers configured, that mode accepts development
// tokens ("Bearer entra:alice") and is for development only. SPECPLAN_DEV_SEED may
// name a JSON file of workspaces and assignments to load into the memory store.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/wire"
)

func main() {
	log := apierr.NewLogger("planapi")
	cfg, err := config.LoadAPI(os.Getenv)
	if err != nil {
		log.Error("invalid configuration", "error", err)
		os.Exit(2)
	}

	// On the memory host a dispatch runs in this process, through the real
	// runner pipeline (dev.go). Real hosts never call it.
	dev := &devDispatch{log: log}
	host, err := wire.Host(context.Background(), cfg.Common, dev.run)
	if err != nil {
		log.Error("cannot start host", "error", err)
		os.Exit(2)
	}
	if cfg.Host == config.HostMemory {
		log.Warn("running with in-memory stores: development only, nothing is persisted")
		var warm []string
		if path := os.Getenv("SPECPLAN_DEV_SEED"); path != "" {
			if warm, err = seed(context.Background(), host.Records, path); err != nil {
				log.Error("cannot load development seed", "error", err)
				os.Exit(2)
			}
		}
		if err := dev.start(context.Background(), host, cfg.Catalog, warm); err != nil {
			log.Error("cannot start the dev harness", "error", err)
			os.Exit(2)
		}
	}

	server, err := api.NewServer(cfg, host, log, apiOptions(cfg))
	if err != nil {
		log.Error("cannot start the API", "error", err)
		os.Exit(2)
	}
	srv := newHTTPServer(cfg.Listen, server.Handler())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// ListenAndServe returns as soon as Shutdown starts; main waits for the
	// shutdown to finish, or in-flight requests and the flush below are cut off.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		// What only this instance's memory holds: counts of refusals not
		// stored one by one.
		server.Close(shutdownCtx)
	}()

	// Finalizes runs nobody reads and prunes by retention while the instance is
	// alive; the host's scheduled trigger covers the time it is scaled to zero.
	go server.Run(ctx)

	log.Info("listening", "addr", cfg.Listen, "host", string(cfg.Host), "profile", cfg.Profile)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server stopped", "error", err)
		os.Exit(1)
	}
	<-stopped
}
