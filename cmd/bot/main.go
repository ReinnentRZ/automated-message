package main

import (
	"context"
	"database/sql"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"aeris-bot/internal/config"
	"aeris-bot/internal/database"
	"aeris-bot/internal/gemini"
	"aeris-bot/internal/setup"
	"aeris-bot/internal/whatsapp"
	"aeris-bot/internal/worker"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	// Root context cancelled gracefully on SIGINT / SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 1. Load configuration; launch Interactive Web Setup Wizard if first-run keys are missing.
	cfg := config.LoadRaw()
	log.Printf("Starting %s WhatsApp Bot...", cfg.StoreName)

	var (
		db       *sql.DB
		repo     *database.Repository
		waClient *whatsapp.Client
	)

	if cfg.NeedsSetup() {
		wizRes, err := setup.RunWizard(ctx, cfg)
		if err != nil {
			log.Fatalf("setup wizard error: %v", err)
		}
		cfg = wizRes.Config
		db = wizRes.DB
		repo = wizRes.Repo
		waClient = wizRes.WAClient
	} else {
		if err := cfg.Validate(); err != nil {
			log.Fatalf("configuration error: %v", err)
		}

		var err error
		db, err = database.Open(cfg.DBPath)
		if err != nil {
			log.Fatalf("database initialization error: %v", err)
		}
		repo = database.NewRepository(db)
		log.Printf("SQLite database ready (WAL mode): %s", cfg.DBPath)

		waClient, err = whatsapp.NewClient(ctx, cfg, repo)
		if err != nil {
			_ = db.Close()
			log.Fatalf("whatsapp initialization error: %v", err)
		}
	}

	defer func() {
		if db != nil {
			if closeErr := db.Close(); closeErr != nil {
				log.Printf("error closing database: %v", closeErr)
			}
		}
	}()

	// 2. Initialize Google Gemini API client with white-label branding.
	aiClient, err := gemini.NewClient(ctx, cfg.GeminiAPIKey, cfg.GeminiModel)
	if err != nil {
		log.Fatalf("gemini initialization error: %v", err)
	}
	aiClient.SetStoreBranding(cfg.StoreName, cfg.CatalogURL)
	log.Printf("Gemini parser client ready (model=%s, store=%q)", cfg.GeminiModel, cfg.StoreName)

	// 3. Wire message router and register event handler.
	router := whatsapp.NewRouter(ctx, waClient, repo, aiClient, cfg)
	waClient.AddEventHandler(router.HandleEvent)

	// 4. Connect WhatsApp if not already connected by the Setup Wizard.
	if !waClient.Raw().IsConnected() {
		if err := waClient.Connect(ctx); err != nil {
			log.Fatalf("whatsapp connect error: %v", err)
		}
	}
	log.Println("WhatsApp client connected.")

	// 5. Start background workers (Failover & Scheduled 00:00 Sales Recap).
	failoverWorker := worker.NewFailoverWorker(
		repo,
		router,
		cfg.FailoverPollInterval,
		cfg.StockCheckTimeout,
	)
	recapWorker := worker.NewRecapWorker(
		repo,
		waClient,
		cfg.StoreName,
		30*time.Second,
	)
	workerDone := make(chan struct{})
	recapDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		failoverWorker.Start(ctx)
	}()
	go func() {
		defer close(recapDone)
		recapWorker.Start(ctx)
	}()

	// 6. Wait for termination signal and shut down gracefully.
	<-ctx.Done()
	log.Printf("Shutdown signal received; stopping %s WhatsApp Bot gracefully...", cfg.StoreName)

	router.Stop()
	<-workerDone
	<-recapDone
	waClient.Disconnect()

	log.Printf("%s WhatsApp Bot stopped cleanly.", cfg.StoreName)
}
