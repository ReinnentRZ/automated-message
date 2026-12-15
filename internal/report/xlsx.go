package report

import (
	"fmt"
	"strings"
	"time"

	"aeris-bot/internal/database"

	"github.com/xuri/excelize/v2"
)

const XLSXMimeType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

type PeriodKind string

const (
	PeriodDaily   PeriodKind = "daily"
	PeriodWeekly  PeriodKind = "weekly"
	PeriodMonthly PeriodKind = "monthly"
)

// PeriodWindow describes a half-open [Start, End) reporting window in local time.
type PeriodWindow struct {
	Kind     PeriodKind
	Key      string // e.g. "2026-12-14", "2026-W50", "2026-11"
	Title    string // e.g. "HARIAN", "MINGGUAN", "BULANAN"
	Label    string // Human-readable date or date range
	Start    time.Time
	End      time.Time
	FileName string
}

// SalesReportInput holds all data needed to render a 3-sheet .xlsx workbook and WhatsApp caption.
type SalesReportInput struct {
	StoreName    string
	Period       PeriodWindow
	Recap        *database.DailyRecap
	Orders       []database.Order
	Leaderboards *database.CustomerLeaderboards
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// startOfWeekMonday returns Monday 00:00:00 of the week containing t.
func startOfWeekMonday(t time.Time) time.Time {
	d := startOfDay(t)
	offset := (int(d.Weekday()) + 6) % 7 // Monday=0 ... Sunday=6
	return d.AddDate(0, 0, -offset)
}

func startOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
}

// WindowForCurrent returns the in-progress calendar window containing now.
func WindowForCurrent(kind PeriodKind, now time.Time) PeriodWindow {
	switch kind {
	case PeriodWeekly:
		start := startOfWeekMonday(now)
		end := start.AddDate(0, 0, 7)
		isoYear, isoWeek := start.ISOWeek()
		key := fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
		label := fmt.Sprintf("%s s/d %s", start.Format("2006-01-02"), end.AddDate(0, 0, -1).Format("2006-01-02"))
		return PeriodWindow{
			Kind:     PeriodWeekly,
			Key:      key,
			Title:    "MINGGUAN",
			Label:    label,
			Start:    start,
			End:      end,
			FileName: fmt.Sprintf("Rekap-Mingguan-%s.xlsx", key),
		}
	case PeriodMonthly:
		start := startOfMonth(now)
		end := start.AddDate(0, 1, 0)
		key := start.Format("2006-01")
		label := fmt.Sprintf("%s s/d %s", start.Format("2006-01-02"), end.AddDate(0, 0, -1).Format("2006-01-02"))
		return PeriodWindow{
			Kind:     PeriodMonthly,
			Key:      key,
			Title:    "BULANAN",
			Label:    label,
			Start:    start,
			End:      end,
			FileName: fmt.Sprintf("Rekap-Bulanan-%s.xlsx", key),
		}
	default:
		start := startOfDay(now)
		end := start.AddDate(0, 0, 1)
		key := start.Format("2006-01-02")
		return PeriodWindow{
			Kind:     PeriodDaily,
			Key:      key,
			Title:    "HARIAN",
			Label:    key,
			Start:    start,
			End:      end,
			FileName: fmt.Sprintf("Rekap-Harian-%s.xlsx", key),
		}
	}
}

// WindowForPrevious returns the most recently completed calendar window before now.
func WindowForPrevious(kind PeriodKind, now time.Time) PeriodWindow {
	switch kind {
	case PeriodWeekly:
		curStart := startOfWeekMonday(now)
		return WindowForCurrent(PeriodWeekly, curStart.AddDate(0, 0, -7))
	case PeriodMonthly:
		curStart := startOfMonth(now)
		return WindowForCurrent(PeriodMonthly, curStart.AddDate(0, -1, 0))
	default:
		curStart := startOfDay(now)
		return WindowForCurrent(PeriodDaily, curStart.AddDate(0, 0, -1))
	}
}

// BuildSalesWorkbook generates a styled 3-sheet .xlsx report in memory:
// 1. Ringkasan, 2. Detail Transaksi, 3. Leaderboard (dual rankings).
func BuildSalesWorkbook(in SalesReportInput) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	storeName := strings.TrimSpace(in.StoreName)
	if storeName == "" {
		storeName = "Toko Digital"
	}
	recap := in.Recap
	if recap == nil {
		recap = &database.DailyRecap{}
	}

	headerStyle, _ := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "#FFFFFF"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#1F4E78"}, Pattern: 1},
		Alignment: &excelize.Alignment{Vertical: "center"},
	})
	sectionStyle, _ := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Size: 12, Color: "#1F4E78"},
	})
	currencyStyle, _ := f.NewStyle(&excelize.Style{
		NumFmt: 3, // #,##0
	})
	boldCurrencyStyle, _ := f.NewStyle(&excelize.Style{
		Font:   &excelize.Font{Bold: true},
		NumFmt: 3,
	})

	// --- Sheet 1: Ringkasan ---
	const sRingkasan = "Ringkasan"
	_ = f.SetSheetName("Sheet1", sRingkasan)
	_ = f.SetCellValue(sRingkasan, "A1", fmt.Sprintf("LAPORAN PENJUALAN %s - %s", in.Period.Title, strings.ToUpper(storeName)))
	_ = f.SetCellStyle(sRingkasan, "A1", "B1", sectionStyle)

	summaryRows := [][2]any{
		{"Nama Toko", storeName},
		{"Jenis Laporan", in.Period.Title},
		{"Periode", in.Period.Label},
		{"Total Pesanan", recap.TotalOrdersCount},
		{"Order Selesai (COMPLETED)", recap.CompletedCount},
		{"Order Pending", recap.PendingCount},
		{"Order Stok Kosong", recap.OutOfStockCount},
		{"Order Batal", recap.CancelledCount},
		{"Total Omzet (Rp)", recap.TotalRevenue},
		{"Total Modal (Rp)", recap.TotalCost},
		{"Estimasi Profit (Rp)", recap.TotalProfit},
	}
	for i, row := range summaryRows {
		r := i + 3
		_ = f.SetCellValue(sRingkasan, fmt.Sprintf("A%d", r), row[0])
		_ = f.SetCellValue(sRingkasan, fmt.Sprintf("B%d", r), row[1])
	}
	_ = f.SetCellStyle(sRingkasan, "B11", "B12", currencyStyle)
	_ = f.SetCellStyle(sRingkasan, "B13", "B13", boldCurrencyStyle)
	_ = f.SetColWidth(sRingkasan, "A", "A", 28)
	_ = f.SetColWidth(sRingkasan, "B", "B", 34)

	// --- Sheet 2: Detail Transaksi ---
	const sDetail = "Detail Transaksi"
	_, _ = f.NewSheet(sDetail)
	detailHeaders := []string{
		"Tanggal", "OrderCode", "No HP / JID", "Produk", "Durasi",
		"Tipe", "Harga Jual", "Modal", "Profit", "Status",
	}
	for idx, h := range detailHeaders {
		cell, _ := excelize.CoordinatesToCellName(idx+1, 1)
		_ = f.SetCellValue(sDetail, cell, h)
	}
	_ = f.SetCellStyle(sDetail, "A1", "J1", headerStyle)

	loc := in.Period.Start.Location()
	if loc == nil {
		loc = time.Local
	}

	for i, o := range in.Orders {
		r := i + 2
		contact := strings.TrimSpace(o.CustomerPhone)
		if contact == "" {
			contact = o.CustomerJID
		}
		var sell, cost, profit int64
		if o.Status == database.StatusCompleted {
			sell = o.SellPrice
			cost = o.CostPrice
			profit = o.SellPrice - o.CostPrice
		}
		_ = f.SetCellStr(sDetail, fmt.Sprintf("A%d", r), o.CreatedAt.In(loc).Format("2006-01-02 15:04"))
		_ = f.SetCellStr(sDetail, fmt.Sprintf("B%d", r), o.OrderCode)
		_ = f.SetCellStr(sDetail, fmt.Sprintf("C%d", r), contact)
		_ = f.SetCellStr(sDetail, fmt.Sprintf("D%d", r), o.AppName)
		_ = f.SetCellStr(sDetail, fmt.Sprintf("E%d", r), o.Duration)
		_ = f.SetCellStr(sDetail, fmt.Sprintf("F%d", r), o.AccountType)
		_ = f.SetCellInt(sDetail, fmt.Sprintf("G%d", r), sell)
		_ = f.SetCellInt(sDetail, fmt.Sprintf("H%d", r), cost)
		_ = f.SetCellInt(sDetail, fmt.Sprintf("I%d", r), profit)
		_ = f.SetCellStr(sDetail, fmt.Sprintf("J%d", r), o.Status)
		_ = f.SetCellStyle(sDetail, fmt.Sprintf("G%d", r), fmt.Sprintf("I%d", r), currencyStyle)
	}
	_ = f.SetColWidth(sDetail, "A", "A", 18)
	_ = f.SetColWidth(sDetail, "B", "B", 22)
	_ = f.SetColWidth(sDetail, "C", "C", 26)
	_ = f.SetColWidth(sDetail, "D", "F", 16)
	_ = f.SetColWidth(sDetail, "G", "I", 15)
	_ = f.SetColWidth(sDetail, "J", "J", 22)

	// --- Sheet 3: Leaderboard ---
	const sLeaderboard = "Leaderboard"
	_, _ = f.NewSheet(sLeaderboard)

	writeLeaderboardTable := func(startRow int, title string, headers []string, entries []database.CustomerRankEntry, spendFirst bool) int {
		_ = f.SetCellValue(sLeaderboard, fmt.Sprintf("A%d", startRow), title)
		_ = f.SetCellStyle(sLeaderboard, fmt.Sprintf("A%d", startRow), fmt.Sprintf("F%d", startRow), sectionStyle)

		headerRow := startRow + 1
		for idx, h := range headers {
			cell, _ := excelize.CoordinatesToCellName(idx+1, headerRow)
			_ = f.SetCellValue(sLeaderboard, cell, h)
		}
		_ = f.SetCellStyle(sLeaderboard, fmt.Sprintf("A%d", headerRow), fmt.Sprintf("F%d", headerRow), headerStyle)

		rowNum := headerRow + 1
		if len(entries) == 0 {
			_ = f.SetCellValue(sLeaderboard, fmt.Sprintf("A%d", rowNum), "(Belum ada order selesai pada periode ini)")
			return rowNum + 2
		}

		for i, e := range entries {
			phone := strings.TrimSpace(e.CustomerPhone)
			if phone == "" {
				phone = "-"
			}
			lastStr := "-"
			if !e.LastOrderAt.IsZero() {
				lastStr = e.LastOrderAt.In(loc).Format("2006-01-02 15:04")
			}

			_ = f.SetCellInt(sLeaderboard, fmt.Sprintf("A%d", rowNum), int64(i+1))
			_ = f.SetCellStr(sLeaderboard, fmt.Sprintf("B%d", rowNum), phone)
			_ = f.SetCellStr(sLeaderboard, fmt.Sprintf("C%d", rowNum), e.CustomerJID)
			if spendFirst {
				_ = f.SetCellInt(sLeaderboard, fmt.Sprintf("D%d", rowNum), e.TotalSpend)
				_ = f.SetCellStyle(sLeaderboard, fmt.Sprintf("D%d", rowNum), fmt.Sprintf("D%d", rowNum), currencyStyle)
				_ = f.SetCellInt(sLeaderboard, fmt.Sprintf("E%d", rowNum), int64(e.OrderCount))
			} else {
				_ = f.SetCellInt(sLeaderboard, fmt.Sprintf("D%d", rowNum), int64(e.OrderCount))
				_ = f.SetCellInt(sLeaderboard, fmt.Sprintf("E%d", rowNum), e.TotalSpend)
				_ = f.SetCellStyle(sLeaderboard, fmt.Sprintf("E%d", rowNum), fmt.Sprintf("E%d", rowNum), currencyStyle)
			}
			_ = f.SetCellStr(sLeaderboard, fmt.Sprintf("F%d", rowNum), lastStr)
			rowNum++
		}
		return rowNum + 2
	}

	var byFreq, bySpend []database.CustomerRankEntry
	if in.Leaderboards != nil {
		byFreq = in.Leaderboards.ByFrequency
		bySpend = in.Leaderboards.BySpend
	}

	nextRow := writeLeaderboardTable(
		1,
		fmt.Sprintf("Top Pelanggan Paling Sering Order (%s)", in.Period.Label),
		[]string{"Rank", "No HP", "JID", "Order Selesai", "Total Belanja (Rp)", "Terakhir Beli"},
		byFreq,
		false,
	)
	writeLeaderboardTable(
		nextRow,
		fmt.Sprintf("Top Pelanggan Nominal Belanja Tertinggi (%s)", in.Period.Label),
		[]string{"Rank", "No HP", "JID", "Total Belanja (Rp)", "Order Selesai", "Terakhir Beli"},
		bySpend,
		true,
	)
	_ = f.SetColWidth(sLeaderboard, "A", "A", 8)
	_ = f.SetColWidth(sLeaderboard, "B", "B", 18)
	_ = f.SetColWidth(sLeaderboard, "C", "C", 28)
	_ = f.SetColWidth(sLeaderboard, "D", "E", 18)
	_ = f.SetColWidth(sLeaderboard, "F", "F", 18)

	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("serialize sales workbook: %w", err)
	}
	return buf.Bytes(), nil
}

// FormatRecapCaption builds the WhatsApp summary message/caption accompanying the .xlsx file.
func FormatRecapCaption(in SalesReportInput) string {
	storeName := strings.TrimSpace(in.StoreName)
	if storeName == "" {
		storeName = "Toko Digital"
	}
	recap := in.Recap
	if recap == nil {
		recap = &database.DailyRecap{}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf(
		"📊 *REKAP %s %s (%s)*\n\n"+
			"📦 Total Pesanan : %d order\n"+
			"✅ Selesai       : %d order\n"+
			"⏳ Pending       : %d order\n"+
			"🚫 Kosong        : %d order\n"+
			"❌ Batal         : %d order\n\n"+
			"💰 Total Omzet   : %s\n"+
			"🧾 Total Modal   : %s\n"+
			"📈 Estimasi Profit : %s",
		in.Period.Title,
		strings.ToUpper(storeName),
		in.Period.Label,
		recap.TotalOrdersCount,
		recap.CompletedCount,
		recap.PendingCount,
		recap.OutOfStockCount,
		recap.CancelledCount,
		formatRupiah(recap.TotalRevenue),
		formatRupiah(recap.TotalCost),
		formatRupiah(recap.TotalProfit),
	))

	if in.Leaderboards != nil && (len(in.Leaderboards.ByFrequency) > 0 || len(in.Leaderboards.BySpend) > 0) {
		b.WriteString("\n\n🏆 *Top 3 Paling Sering Order:*")
		for i, e := range topN(in.Leaderboards.ByFrequency, 3) {
			b.WriteString(fmt.Sprintf("\n%d. %s — %dx (%s)", i+1, displayCustomer(e), e.OrderCount, formatRupiah(e.TotalSpend)))
		}
		b.WriteString("\n\n💎 *Top 3 Nominal Belanja Tertinggi:*")
		for i, e := range topN(in.Leaderboards.BySpend, 3) {
			b.WriteString(fmt.Sprintf("\n%d. %s — %s (%dx)", i+1, displayCustomer(e), formatRupiah(e.TotalSpend), e.OrderCount))
		}
	}

	return b.String()
}

func topN(entries []database.CustomerRankEntry, n int) []database.CustomerRankEntry {
	if len(entries) <= n {
		return entries
	}
	return entries[:n]
}

func displayCustomer(e database.CustomerRankEntry) string {
	if p := strings.TrimSpace(e.CustomerPhone); p != "" {
		return p
	}
	return e.CustomerJID
}

func formatRupiah(amount int64) string {
	neg := amount < 0
	if neg {
		amount = -amount
	}
	s := fmt.Sprintf("%d", amount)
	var out strings.Builder
	if neg {
		out.WriteString("-Rp ")
	} else {
		out.WriteString("Rp ")
	}
	rem := len(s) % 3
	if rem > 0 {
		out.WriteString(s[:rem])
		if len(s) > rem {
			out.WriteByte('.')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			out.WriteByte('.')
		}
		out.WriteString(s[i : i+3])
	}
	return out.String()
}
