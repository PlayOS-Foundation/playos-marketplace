// SPDX-License-Identifier: AGPL-3.0-only

// Command marketplaced is the hosted API-first PlayOS marketplace service
// (Sprint 117): publisher upload/verification, signed catalog, package downloads.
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

	"github.com/PlayOS-Foundation/playos-marketplace/internal/auth"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/httpapi"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market/migrations"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/storage"
)

func main() {
	migrateOnly := flag.Bool("migrate", false, "run database migrations and exit")
	flag.Parse()
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("marketplaced: config: %v", err)
	}
	logger := log.New(os.Stderr, "marketplaced ", log.LstdFlags|log.LUTC)
	logger.Printf("starting store_id=%s name=%q public_base=%s data_dir=%s addr=%s store_key_fingerprint=%s allowed_keys=%d",
		cfg.StoreID, cfg.StoreName, cfg.PublicBaseURL, cfg.DataDir, cfg.HTTPAddr,
		cfg.StoreKeyFingerprint, len(cfg.AllowedPublicKeys))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	db, err := market.OpenDB(ctx, cfg.DatabaseURL)
	if err != nil {
		cancel()
		log.Fatalf("marketplaced: database: %v", err)
	}
	if err := market.RunMigrations(ctx, db, migrations.Files); err != nil {
		cancel()
		_ = db.Close()
		log.Fatalf("marketplaced: migrations: %v", err)
	}
	cancel()
	repo := market.NewPostgresRepository(db)
	defer repo.Close()
	if *migrateOnly {
		logger.Printf("migrations complete")
		return
	}

	store, err := storage.NewFS(cfg.DataDir)
	if err != nil {
		log.Fatalf("marketplaced: storage: %v", err)
	}
	verifier, err := auth.NewVerifier(auth.Config{
		Issuer:  cfg.Issuer,
		JWKSURL: cfg.JWKSURL,
		Clients: cfg.Clients,
	})
	if err != nil {
		log.Fatalf("marketplaced: auth: %v", err)
	}
	srv, err := httpapi.NewServer(cfg, repo, store, verifier)
	if err != nil {
		log.Fatalf("marketplaced: server: %v", err)
	}
	initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := srv.Init(initCtx); err != nil {
		initCancel()
		log.Fatalf("marketplaced: catalog init: %v", err)
	}
	initCancel()
	// Log the store public key (not the seed) so operators can record it.
	logger.Printf("store public key=%s", keys.PublicKeyBase64(cfg.StorePublicKey))

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpapi.LogRequest(srv, logger),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Printf("listening on %s", cfg.HTTPAddr)
		errCh <- httpSrv.ListenAndServe()
	}()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		logger.Printf("shutting down (%s)", sig)
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("http server error: %v", err)
		}
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Printf("shutdown: %v", err)
	}
}
