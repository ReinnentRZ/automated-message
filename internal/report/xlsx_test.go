package report

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"aeris-bot/internal/database"

	"github.com/xuri/excelize/v2"
)

func TestPeriodWindows(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	// Tuesday 2026-12-15 10:30 WIB
	now := time.Date(2026, 12, 15, 10, 30, 0, 0, loc)

	prevDay := WindowForPrevious(PeriodDaily, now)
	if prevDay.Key != "2026-12-14" || !prevDay.Start.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, loc)) || !prevDay.End.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected prevDay: %+v", prevDay)
	}

	// Previous week (Mon 2026-12-07 00:00 -> Mon 2026-12-14 00:00)
	prevWeek := WindowForPrevious(PeriodWeekly, now)
	if !prevWeek.Start.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, loc)) || !prevWeek.End.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected prevWeek: %+v", prevWeek)
	}

	// Previous month (2026-11-01 00:00 -> 2026-12-01 00:00)
	prevMonth := WindowForPrevious(PeriodMonthly, now)
	if prevMonth.Key != "2026-11" || !prevMonth.Start.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, loc)) || !prevMonth.End.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected prevMonth: %+v", prevMonth)
	}

	// Current week (Mon 2026-12-14 00:00 -> Mon 2026-12-21 00:00)
	curWeek := WindowForCurrent(PeriodWeekly, now)
	if !curWeek.Start.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, loc)) || !curWeek.End.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected curWeek: %+v", curWeek)
	}

	// Current month (2026-12-01 00:00 -> 2027-01-01 00:00)
	curMonth := WindowForCurrent(PeriodMonthly, now)
	if curMonth.Key != "2026-12" || !curMonth.Start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) || !curMonth.End.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected curMonth: %+v", curMonth)
	}
}

func TestBuildSalesWorkbookSheetsAndValues(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)
	period := WindowForCurrent(PeriodDaily, now)

	in := SalesReportInput{
		StoreName: "Toko Bintang",
		Period:    period,
		Recap: &database.DailyRecap{
			Date:             "2026-12-15",
			TotalOrdersCount: 2,
			CompletedCount:   1,
			CancelledCount:   1,
			TotalRevenue:     50000,
			TotalCost:        20000,
			TotalProfit:      30000,
		},
		Orders: []database.Order{
			{
				OrderCode:     "ORD-001",
				CustomerJID:   "6281234567890@s.whatsapp.net",
				CustomerPhone: "6281234567890",
				AppName:       "Canva Prem",
				Duration:      "1 Tahun",
				AccountType:   "Member",
				SellPrice:     50000,
				CostPrice:     20000,
				Status:        database.StatusCompleted,
				CreatedAt:     now,
			},
			{
				OrderCode:     "ORD-002",
				CustomerJID:   "6289999999999@s.whatsapp.net",
				CustomerPhone: "6289999999999",
				AppName:       "Netflix",
				Duration:      "1 Bulan",
				AccountType:   "1p1u",
				SellPrice:     35000,
				CostPrice:     15000,
				Status:        database.StatusCancelled,
				CreatedAt:     now.Add(10 * time.Minute),
			},
		},
		Leaderboards: &database.CustomerLeaderboards{
			ByFrequency: []database.CustomerRankEntry{
				{CustomerJID: "6281234567890@s.whatsapp.net", CustomerPhone: "6281234567890", OrderCount: 3, TotalSpend: 30000, LastOrderAt: now},
			},
			BySpend: []database.CustomerRankEntry{
				{CustomerJID: "6287777777777@s.whatsapp.net", CustomerPhone: "", OrderCount: 1, TotalSpend: 100000, LastOrderAt: now},
			},
		},
	}

	raw, err := BuildSalesWorkbook(in)
	if err != nil {
		t.Fatalf("BuildSalesWorkbook: %v", err)
	}

	f, err := excelize.OpenReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("excelize.OpenReader: %v", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) != 3 || sheets[0] != "Ringkasan" || sheets[1] != "Detail Transaksi" || sheets[2] != "Leaderboard" {
		t.Fatalf("unexpected sheets: %v", sheets)
	}

	// Row 2 = COMPLETED order (ORD-001)
	phone1, _ := f.GetCellValue("Detail Transaksi", "C2")
	if phone1 != "6281234567890" {
		t.Fatalf("expected phone as string, got %q", phone1)
	}
	profit1, _ := f.GetCellValue("Detail Transaksi", "I2")
	if !strings.Contains(profit1, "30,000") && profit1 != "30000" {
		t.Fatalf("expected COMPLETED profit 30000, got %q", profit1)
	}

	// Row 3 = CANCELLED order (ORD-002): sell, cost, profit must be 0.
	for _, cell := range []string{"G3", "H3", "I3"} {
		val, _ := f.GetCellValue("Detail Transaksi", cell)
		if val != "0" && !strings.HasSuffix(val, " 0") && val != "Rp 0" {
			t.Fatalf("expected zeroed monetary value at %s for non-COMPLETED order, got %q", cell, val)
		}
	}

	// Leaderboard sheet must include both sections and fallback JID when phone is empty.
	rows, err := f.GetRows("Leaderboard")
	if err != nil {
		t.Fatalf("GetRows(Leaderboard): %v", err)
	}
	joined := ""
	for _, r := range rows {
		joined += strings.Join(r, " | ") + "\n"
	}
	if !strings.Contains(joined, "Paling Sering Order") || !strings.Contains(joined, "Nominal Belanja Tertinggi") {
		t.Fatalf("missing dual leaderboard headers:\n%s", joined)
	}
	if !strings.Contains(joined, "6287777777777@s.whatsapp.net") {
		t.Fatalf("expected JID fallback in leaderboard when phone is empty:\n%s", joined)
	}

	// Caption must include store name and Top 3 leaderboard highlights.
	caption := FormatRecapCaption(in)
	if !strings.Contains(caption, "TOKO BINTANG") || !strings.Contains(caption, "Paling Sering Order") || !strings.Contains(caption, "Nominal Belanja Tertinggi") {
		t.Fatalf("unexpected recap caption:\n%s", caption)
	}
}
