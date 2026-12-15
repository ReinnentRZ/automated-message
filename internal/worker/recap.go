package worker

import (
	"context"
	"log"
	"time"

	"aeris-bot/internal/database"
	"aeris-bot/internal/report"
)

const (
	settingLastDailyRecap   = "last_daily_recap"
	settingLastWeeklyRecap  = "last_weekly_recap"
	settingLastMonthlyRecap = "last_monthly_recap"
)

// RecapDocumentSender abstracts sending generated .xlsx reports to the owner's Self-Chat.
type RecapDocumentSender interface {
	SendSelfDocument(ctx context.Context, fileName string, data []byte, mimeType, caption string) error
}

// RecapWorker checks for newly completed daily (00:00), weekly (Monday 00:00), and
// monthly (1st of month 00:00) periods, catching up missed schedules after downtime,
// skipping zero-order periods, and persisting sent keys in SQLite bot_settings.
type RecapWorker struct {
	repo      *database.Repository
	sender    RecapDocumentSender
	storeName string
	interval  time.Duration
	nowFn     func() time.Time
}

func NewRecapWorker(
	repo *database.Repository,
	sender RecapDocumentSender,
	storeName string,
	interval time.Duration,
) *RecapWorker {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return &RecapWorker{
		repo:      repo,
		sender:    sender,
		storeName: storeName,
		interval:  interval,
		nowFn:     time.Now,
	}
}

// Start runs an immediate catch-up/seed pass and then polls until ctx is cancelled.
func (w *RecapWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	log.Printf("[RecapWorker] started (poll_interval=%v)", w.interval)
	w.RunOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Println("[RecapWorker] stopped cleanly")
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// RunOnce evaluates daily, weekly, and monthly previous-period windows.
func (w *RecapWorker) RunOnce(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	now := w.nowFn()
	schedules := []struct {
		kind       report.PeriodKind
		settingKey string
	}{
		{report.PeriodDaily, settingLastDailyRecap},
		{report.PeriodWeekly, settingLastWeeklyRecap},
		{report.PeriodMonthly, settingLastMonthlyRecap},
	}

	for _, s := range schedules {
		w.processSchedule(tickCtx, s.kind, s.settingKey, now)
	}
}

func (w *RecapWorker) processSchedule(ctx context.Context, kind report.PeriodKind, settingKey string, now time.Time) {
	window := report.WindowForPrevious(kind, now)

	lastSent, exists, err := w.repo.GetBotSetting(ctx, settingKey)
	if err != nil {
		log.Printf("[RecapWorker] read %s error: %v", settingKey, err)
		return
	}

	// First-run seed: record the previous completed period without blasting historical reports.
	if !exists {
		if err := w.repo.SetBotSetting(ctx, settingKey, window.Key); err != nil {
			log.Printf("[RecapWorker] seed %s=%s error: %v", settingKey, window.Key, err)
		} else {
			log.Printf("[RecapWorker] seeded initial %s=%s", settingKey, window.Key)
		}
		return
	}

	if lastSent == window.Key {
		return
	}

	recap, err := w.repo.GetRecapByRange(ctx, window.Start, window.End)
	if err != nil {
		log.Printf("[RecapWorker] GetRecapByRange(%s) error: %v", window.Key, err)
		return
	}

	// Zero-order period: stay silent, but mark as processed so we don't re-query every tick.
	if recap.TotalOrdersCount == 0 {
		if err := w.repo.SetBotSetting(ctx, settingKey, window.Key); err != nil {
			log.Printf("[RecapWorker] mark empty %s=%s error: %v", settingKey, window.Key, err)
		}
		return
	}

	orders, err := w.repo.ListOrdersByRange(ctx, window.Start, window.End)
	if err != nil {
		log.Printf("[RecapWorker] ListOrdersByRange(%s) error: %v", window.Key, err)
		return
	}
	leaderboards, err := w.repo.GetCustomerLeaderboards(ctx, window.Start, window.End, 10)
	if err != nil {
		log.Printf("[RecapWorker] GetCustomerLeaderboards(%s) error: %v", window.Key, err)
		return
	}

	in := report.SalesReportInput{
		StoreName:    w.storeName,
		Period:       window,
		Recap:        recap,
		Orders:       orders,
		Leaderboards: leaderboards,
	}
	xlsxBytes, err := report.BuildSalesWorkbook(in)
	if err != nil {
		log.Printf("[RecapWorker] BuildSalesWorkbook(%s) error: %v", window.Key, err)
		return
	}
	caption := report.FormatRecapCaption(in)

	if err := w.sender.SendSelfDocument(ctx, window.FileName, xlsxBytes, report.XLSXMimeType, caption); err != nil {
		log.Printf("[RecapWorker] send %s failed (will retry next tick): %v", window.FileName, err)
		return
	}

	if err := w.repo.SetBotSetting(ctx, settingKey, window.Key); err != nil {
		log.Printf("[RecapWorker] save %s=%s error: %v", settingKey, window.Key, err)
		return
	}
	log.Printf("[RecapWorker] sent scheduled %s report (%s, orders=%d)", window.Title, window.FileName, recap.TotalOrdersCount)
}
