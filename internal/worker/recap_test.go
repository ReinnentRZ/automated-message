package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aeris-bot/internal/database"
)

type fakeRecapDoc struct {
	FileName string
	Data     []byte
	MimeType string
	Caption  string
}

type fakeRecapSender struct {
	docs []fakeRecapDoc
	err  error
}

func (f *fakeRecapSender) SendSelfDocument(_ context.Context, fileName string, data []byte, mimeType, caption string) error {
	if f.err != nil {
		return f.err
	}
	f.docs = append(f.docs, fakeRecapDoc{
		FileName: fileName,
		Data:     data,
		MimeType: mimeType,
		Caption:  caption,
	})
	return nil
}

func insertWorkerOrder(t *testing.T, repo *database.Repository, code string, sell, cost int64, createdAt time.Time) {
	t.Helper()
	_, err := repo.DB().Exec(`
		INSERT INTO orders (
			order_code, customer_jid, app_name, customer_phone, duration, account_type,
			sell_price, cost_price, status, created_at, updated_at
		) VALUES (?, '628111@s.whatsapp.net', 'Canva Prem', '08111', '1 Bulan', 'Member', ?, ?, 'COMPLETED', ?, ?)
	`, code, sell, cost,
		createdAt.UTC().Format("2006-01-02 15:04:05"),
		createdAt.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		t.Fatalf("insert order %s: %v", code, err)
	}
}

func TestRecapWorkerFirstRunCatchUpZeroSkipAndRetry(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(":memory:")
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	defer db.Close()

	repo := database.NewRepository(db)
	sender := &fakeRecapSender{}
	loc := time.FixedZone("WIB", 7*3600)

	// Start on Sunday 2026-12-27 10:00 WIB with an old order from yesterday (2026-12-26).
	currentNow := time.Date(2026, 12, 27, 10, 0, 0, 0, loc)
	insertWorkerOrder(t, repo, "ORD-HIST", 25000, 10000, currentNow.AddDate(0, 0, -1))

	w := NewRecapWorker(repo, sender, "Toko Demo", 30*time.Second)
	w.nowFn = func() time.Time { return currentNow }

	// 1. First run seeds last_*_recap without sending historical reports.
	w.RunOnce(ctx)
	if len(sender.docs) != 0 {
		t.Fatalf("expected 0 docs on first-run seed, got %d", len(sender.docs))
	}

	// 2. Add an order on Sunday 2026-12-27 15:00 WIB, then simulate PC turning on Monday 2026-12-28 08:00 WIB (missed 00:00).
	insertWorkerOrder(t, repo, "ORD-SUN", 50000, 20000, time.Date(2026, 12, 27, 15, 0, 0, 0, loc))
	currentNow = time.Date(2026, 12, 28, 8, 0, 0, 0, loc)

	// Simulate transient send failure first: must NOT mark sent.
	sender.err = errors.New("temporary offline")
	w.RunOnce(ctx)
	if len(sender.docs) != 0 {
		t.Fatalf("expected 0 docs while send fails, got %d", len(sender.docs))
	}

	// Recover send: should catch up BOTH Daily (2026-12-27) and Weekly (2026-W52).
	sender.err = nil
	w.RunOnce(ctx)
	if len(sender.docs) != 2 {
		t.Fatalf("expected 2 docs (daily + weekly catch-up), got %d", len(sender.docs))
	}
	if !strings.Contains(sender.docs[0].FileName, "Rekap-Harian-2026-12-27.xlsx") {
		t.Fatalf("unexpected daily filename: %s", sender.docs[0].FileName)
	}
	if !strings.Contains(sender.docs[1].FileName, "Rekap-Mingguan-") {
		t.Fatalf("unexpected weekly filename: %s", sender.docs[1].FileName)
	}

	// Running again on the same day must NOT resend duplicates.
	w.RunOnce(ctx)
	if len(sender.docs) != 2 {
		t.Fatalf("expected no duplicate sends, got %d", len(sender.docs))
	}

	// 3. Advance to Tuesday 2026-12-29 00:05 WIB with ZERO orders on Monday 2026-12-28 -> must send NOTHING.
	currentNow = time.Date(2026, 12, 29, 0, 5, 0, 0, loc)
	w.RunOnce(ctx)
	if len(sender.docs) != 2 {
		t.Fatalf("expected zero-order day to send nothing, got %d total docs", len(sender.docs))
	}

	// 4. Advance to 2027-01-01 00:05 WIB -> December 2026 had orders, so Monthly report must be sent.
	currentNow = time.Date(2027, 1, 1, 0, 5, 0, 0, loc)
	w.RunOnce(ctx)
	if len(sender.docs) != 3 {
		t.Fatalf("expected monthly report on Jan 1 (total 3 docs), got %d", len(sender.docs))
	}
	if !strings.Contains(sender.docs[2].FileName, "Rekap-Bulanan-2026-12.xlsx") {
		t.Fatalf("unexpected monthly filename: %s", sender.docs[2].FileName)
	}
}
