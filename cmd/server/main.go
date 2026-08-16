// Command ecopatrol starts the ecological patrol management backend. It wires
// the domain, store, application services, background workers and HTTP
// transport, then serves on the configured address (default :49008).
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ecopatrol/internal/app"
	"ecopatrol/internal/config"
	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
	"ecopatrol/internal/transport"
	"ecopatrol/internal/worker"
)

func main() {
	cfgPath := flag.String("config", "config.json", "path to config file")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	st := store.New()
	svc := app.New(st,
		app.WithPolicy(domain.CheckInPolicy{
			MaxInterval:     cfg.CheckInMaxInterval.D(),
			DeviationMeters: cfg.RouteDeviationMeters,
		}),
		app.WithSLA(cfg.IncidentSyncSLA.D()),
	)
	recovery := app.NewRecovery(st, app.RealClock(), cfg.HeartbeatStaleAfter.D())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Background workers: incident bureau-sync and device-disconnect recovery.
	workers := []worker.Worker{
		worker.NewIncidentSyncWorker(svc, cfg.SyncInterval.D()),
		worker.NewRecoveryWorker(recovery, cfg.RecoveryInterval.D()),
	}
	for _, w := range workers {
		w := w
		go func() {
			if err := w.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("worker stopped: %v", err)
			}
		}()
	}

	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           transport.New(svc, recovery).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		log.Println("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	log.Printf("ecopatrol listening on %s", cfg.HTTPAddr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server: %v", err)
	}
	os.Exit(0)
}
