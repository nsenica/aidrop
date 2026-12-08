package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/httpapi"
	"aidrop/internal/storage"
	"aidrop/internal/zipsite"
)

func main() {
	if err := runCommand(os.Args[1:]); err != nil {
		slog.Error("AI Drop failed", "error", err)
		os.Exit(1)
	}
}

func runCommand(args []string) error {
	if len(args) == 0 {
		return run()
	}
	if args[0] != "migrate" {
		return fmt.Errorf("unknown command %q; use aidrop migrate -help", args[0])
	}
	flags := flag.NewFlagSet("aidrop migrate", flag.ContinueOnError)
	source := flags.String("source", "", "stopped legacy data directory")
	destination := flags.String("destination", "", "separate empty or resumable v2 data directory")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *source == "" || *destination == "" || flags.NArg() != 0 {
		return errors.New("usage: aidrop migrate -source LEGACY_DIR -destination V2_DIR")
	}
	if err := storage.MigrateLegacy(*source, *destination, func(body []byte) (string, map[string][]byte, error) {
		site, err := zipsite.ExtractLegacy(body)
		return site.EntryPoint, site.Files, err
	}); err != nil {
		return fmt.Errorf("migrate artifact storage: %w", err)
	}
	slog.Info("offline migration complete", "destination", *destination)
	return nil
}

func run() error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}
	repository, err := storage.OpenV2(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open artifact storage: %w", err)
	}

	defer repository.Close()

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           httpapi.NewHandler(cfg, repository),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ListenAndServe()
	}()

	slog.Info("starting AI Drop", "listen_addr", cfg.ListenAddr, "data_dir", cfg.DataDir)
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return fmt.Errorf("shut down HTTP server: %w", err)
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	}
}
