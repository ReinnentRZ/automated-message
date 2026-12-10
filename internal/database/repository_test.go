package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenMigrateSeedAndDynamicRanking(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aeris_test.db")

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	// Verify WAL mode is active.
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	repo := NewRepository(db)

	// Verify full Aeris Store catalog seeding (115 items) and idempotency.
	allProducts, err := repo.ListActiveProducts(ctx)
	if err != nil {
		t.Fatalf("ListActiveProducts failed: %v", err)
	}
	if len(allProducts) != len(initialCatalog) || len(allProducts) != 115 {
		t.Fatalf("expected %d seeded products, got %d", len(initialCatalog), len(allProducts))
	}
	if err := seed(db); err != nil {
		t.Fatalf("idempotent re-seed failed: %v", err)
	}
	allProductsAfter, err := repo.ListActiveProducts(ctx)
	if err != nil || len(allProductsAfter) != 115 {
		t.Fatalf("expected 115 products after re-seed, got %d (err=%v)", len(allProductsAfter), err)
	}

	// Verify seeded product ("Canva Prem", "1 Tahun", "Member", 35000, 0).
	prod, err := repo.FindProduct(ctx, "Canva Prem", "1 Tahun", "Member")
	if err != nil {
		t.Fatalf("FindProduct failed: %v", err)
	}
	if prod.SellPrice != 35000 || prod.CostPrice != 0 {
		t.Fatalf("unexpected seed prices: sell=%d cost=%d", prod.SellPrice, prod.CostPrice)
	}

	// Verify admin catalog helpers: UpsertProduct, UpdateProductSellPrice, DeactivateProduct.
	if err := repo.UpsertProduct(ctx, "Spotify", "1 Bulan", "Individual", 25000, 12000); err != nil {
		t.Fatalf("UpsertProduct failed: %v", err)
	}
	updated, err := repo.UpdateProductSellPrice(ctx, "Spotify", "1 Bulan", "Individual", 27000)
	if err != nil || !updated {
		t.Fatalf("UpdateProductSellPrice failed: updated=%v err=%v", updated, err)
	}
	spot, err := repo.FindProduct(ctx, "Spotify", "1 Bulan", "Individual")
	if err != nil || spot.SellPrice != 27000 || spot.CostPrice != 12000 {
		t.Fatalf("unexpected Spotify product after update: %+v err=%v", spot, err)
	}
	removed, err := repo.DeactivateProduct(ctx, "Spotify", "1 Bulan", "Individual")
	if err != nil || !removed {
		t.Fatalf("DeactivateProduct failed: removed=%v err=%v", removed, err)
	}
	if _, err := repo.FindProduct(ctx, "Spotify", "1 Bulan", "Individual"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for deactivated product, got %v", err)
	}

	// Verify UpsertSupplierGroup helper.
	if err := repo.UpsertSupplierGroup(ctx, "33333@g.us", "Supplier Baru", 5); err != nil {
		t.Fatalf("UpsertSupplierGroup failed: %v", err)
	}

	// Insert two supplier groups and verify dynamic 4-day rolling response time ranking.
	_, err = db.ExecContext(ctx, `
		INSERT INTO supplier_groups (group_jid, name, base_priority, is_active) VALUES
		('11111@g.us', 'Supplier Slow', 1, 1),
		('22222@g.us', 'Supplier Fast', 10, 1);
	`)
	if err != nil {
		t.Fatalf("insert supplier_groups: %v", err)
	}

	gSlow, err := repo.GetSupplierGroupByJID(ctx, "11111@g.us")
	if err != nil {
		t.Fatalf("get slow group: %v", err)
	}
	gFast, err := repo.GetSupplierGroupByJID(ctx, "22222@g.us")
	if err != nil {
		t.Fatalf("get fast group: %v", err)
	}

	_ = repo.LogSupplierResponse(ctx, gSlow.ID, "admin1@s.whatsapp.net", 0, ResponseReady, 240.0)
	_ = repo.LogSupplierResponse(ctx, gFast.ID, "admin2@s.whatsapp.net", 0, ResponseReady, 15.0)

	ranked, err := repo.GetRankedSupplierGroups(ctx, nil, 4)
	if err != nil {
		t.Fatalf("GetRankedSupplierGroups: %v", err)
	}
	if len(ranked) != 3 || ranked[0].ID != gFast.ID || ranked[2].ID != gSlow.ID {
		t.Fatalf("expected Supplier Fast first and Supplier Slow last, got %+v", ranked)
	}

	// Verify Auto-Pause & /resume by phone number.
	custJID := "6281234567890@s.whatsapp.net"
	if err := repo.PauseChat(ctx, custJID, time.Hour, "manual_test"); err != nil {
		t.Fatalf("PauseChat: %v", err)
	}
	paused, _, err := repo.IsChatPaused(ctx, custJID)
	if err != nil || !paused {
		t.Fatalf("expected chat to be paused, got paused=%v err=%v", paused, err)
	}
	resumed, err := repo.ResumeChat(ctx, "081234567890")
	if err != nil || resumed != 1 {
		t.Fatalf("expected 1 resumed chat, got %d err=%v", resumed, err)
	}
	paused, _, _ = repo.IsChatPaused(ctx, custJID)
	if paused {
		t.Fatalf("expected chat to be unpaused after ResumeChat")
	}

	// Verify bot_sent_messages tracking.
	if err := repo.RecordBotSentMessage(ctx, "MSG-001", custJID); err != nil {
		t.Fatalf("RecordBotSentMessage: %v", err)
	}
	isBot, err := repo.IsBotSentMessage(ctx, "MSG-001")
	if err != nil || !isBot {
		t.Fatalf("expected MSG-001 to be tracked as bot-sent")
	}
}
