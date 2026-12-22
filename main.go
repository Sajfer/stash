// Stash is a small paste board: links, text, pictures and files, saved for
// later and shared between devices.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/sajfer/stash/internal/link"
	"github.com/sajfer/stash/internal/server"
	"github.com/sajfer/stash/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("stash stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	maxUploadMB, err := strconv.ParseInt(env("STASH_MAX_UPLOAD_MB", "512"), 10, 64)
	if err != nil || maxUploadMB < 1 {
		return errors.New("STASH_MAX_UPLOAD_MB must be a positive number")
	}
	fetchLinks, err := strconv.ParseBool(env("STASH_FETCH_LINKS", "true"))
	if err != nil {
		return errors.New("STASH_FETCH_LINKS must be true or false")
	}
	maxMediaMB, err := strconv.ParseInt(env("STASH_MAX_MEDIA_MB", "100"), 10, 64)
	if err != nil || maxMediaMB < 1 {
		return errors.New("STASH_MAX_MEDIA_MB must be a positive number")
	}

	st, err := store.Open(env("STASH_DATA_DIR", "data"))
	if err != nil {
		return err
	}
	defer st.Close()

	opts := server.Options{MaxUpload: maxUploadMB << 20}
	if fetchLinks {
		opts.FetchLink = link.NewFetcher(maxMediaMB << 20).Fetch
	}
	app := server.New(st, opts)

	srv := &http.Server{
		Addr:              env("STASH_ADDR", ":8080"),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	// Event streams never end by themselves, so end them before waiting for
	// the open requests
	srv.RegisterOnShutdown(app.Stop)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("stash is listening", "addr", srv.Addr)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	app.Wait()
	return err
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
