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

func TestRangeRecapOrdersLeaderboardAndSettings(t *testing.T) {
	ctx := context.Background()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory db: %v", err)
	}
	defer db.Close()

	repo := NewRepository(db)

	// 1. Test bot_settings get/set/upsert.
	if _, ok, err := repo.GetBotSetting(ctx, "last_daily_recap"); err != nil || ok {
		t.Fatalf("expected missing key, got ok=%v err=%v", ok, err)
	}
	if err := repo.SetBotSetting(ctx, "last_daily_recap", "2026-12-14"); err != nil {
		t.Fatalf("SetBotSetting insert: %v", err)
	}
	if err := repo.SetBotSetting(ctx, "last_daily_recap", "2026-12-15"); err != nil {
		t.Fatalf("SetBotSetting upsert: %v", err)
	}
	val, ok, err := repo.GetBotSetting(ctx, "last_daily_recap")
	if err != nil || !ok || val != "2026-12-15" {
		t.Fatalf("expected 2026-12-15, got val=%q ok=%v err=%v", val, ok, err)
	}

	// 2. Seed orders across time boundaries (UTC timestamps in SQLite).
	loc := time.FixedZone("WIB", 7*3600)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	dayEnd := dayStart.AddDate(0, 0, 1)

	insertOrder := func(code, jid, phone, app string, sell, cost int64, status string, createdAt time.Time) {
		t.Helper()
		_, err := db.ExecContext(ctx, `
			INSERT INTO orders (
				order_code, customer_jid, app_name, customer_phone, duration, account_type,
				sell_price, cost_price, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, '1 Bulan', 'Member', ?, ?, ?, ?, ?)
		`, code, jid, app, phone, sell, cost, status,
			createdAt.UTC().Format("2006-01-02 15:04:05"),
			createdAt.UTC().Format("2006-01-02 15:04:05"))
		if err != nil {
			t.Fatalf("insert order %s: %v", code, err)
		}
	}

	// Outside window (previous day 23:30 WIB).
	insertOrder("ORD-OLD", "628111@s.whatsapp.net", "08111", "Canva", 99000, 50000, StatusCompleted, dayStart.Add(-30*time.Minute))

	// Inside window:
	// Cust A: 3 completed orders @ 10k (cost 4k) => freq #1 (3 orders, 30k total).
	insertOrder("ORD-A1", "628100@s.whatsapp.net", "08100", "Canva", 10000, 4000, StatusCompleted, dayStart.Add(1*time.Hour))
	insertOrder("ORD-A2", "628100@s.whatsapp.net", "08100", "Canva", 10000, 4000, StatusCompleted, dayStart.Add(2*time.Hour))
	insertOrder("ORD-A3", "628100@s.whatsapp.net", "08100", "Canva", 10000, 4000, StatusCompleted, dayStart.Add(3*time.Hour))
	// Cust B: 1 completed order @ 100k (cost 60k) => spend #1 (1 order, 100k total).
	insertOrder("ORD-B1", "628200@s.whatsapp.net", "", "Netflix", 100000, 60000, StatusCompleted, dayStart.Add(4*time.Hour))
	// Non-completed orders in window (must NOT affect revenue/cost/profit or leaderboard).
	insertOrder("ORD-C1", "628300@s.whatsapp.net", "08300", "Vidio", 50000, 20000, StatusCancelled, dayStart.Add(5*time.Hour))
	insertOrder("ORD-C2", "628300@s.whatsapp.net", "08300", "Vidio", 40000, 15000, StatusCheckingStock, dayStart.Add(6*time.Hour))

	recap, err := repo.GetRecapByRange(ctx, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("GetRecapByRange: %v", err)
	}
	if recap.TotalOrdersCount != 6 || recap.CompletedCount != 4 || recap.CancelledCount != 1 || recap.PendingCount != 1 {
		t.Fatalf("unexpected recap counts: %+v", recap)
	}
	if recap.TotalRevenue != 130000 || recap.TotalCost != 72000 || recap.TotalProfit != 58000 {
		t.Fatalf("unexpected recap money: %+v", recap)
	}

	orders, err := repo.ListOrdersByRange(ctx, dayStart, dayEnd)
	if err != nil {
		t.Fatalf("ListOrdersByRange: %v", err)
	}
	if len(orders) != 6 || orders[0].OrderCode != "ORD-A1" || orders[5].OrderCode != "ORD-C2" {
		t.Fatalf("unexpected ListOrdersByRange len=%d", len(orders))
	}

	lb, err := repo.GetCustomerLeaderboards(ctx, dayStart, dayEnd, 10)
	if err != nil {
		t.Fatalf("GetCustomerLeaderboards: %v", err)
	}
	if len(lb.ByFrequency) != 2 || lb.ByFrequency[0].CustomerJID != "628100@s.whatsapp.net" || lb.ByFrequency[0].OrderCount != 3 {
		t.Fatalf("unexpected ByFrequency: %+v", lb.ByFrequency)
	}
	if len(lb.BySpend) != 2 || lb.BySpend[0].CustomerJID != "628200@s.whatsapp.net" || lb.BySpend[0].TotalSpend != 100000 {
		t.Fatalf("unexpected BySpend: %+v", lb.BySpend)
	}
}
