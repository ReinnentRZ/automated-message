package worker

import (
	"context"
	"log"
	"time"

	"aeris-bot/internal/database"
)

// StockFailoverDispatcher abstracts routing an order to the next ranked supplier group.
type StockFailoverDispatcher interface {
	DispatchStockCheckToNextGroup(ctx context.Context, order *database.Order) error
}

// FailoverWorker periodically inspects CHECKING_STOCK orders that exceeded the
// configured timeout (default 5 minutes), logs a TIMEOUT penalty for dynamic 3-4 day
// supplier ranking, and fails the order over to the next priority supplier group.
type FailoverWorker struct {
	repo       *database.Repository
	dispatcher StockFailoverDispatcher
	interval   time.Duration
	timeout    time.Duration
}

func NewFailoverWorker(
	repo *database.Repository,
	dispatcher StockFailoverDispatcher,
	interval time.Duration,
	timeout time.Duration,
) *FailoverWorker {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return &FailoverWorker{
		repo:       repo,
		dispatcher: dispatcher,
		interval:   interval,
		timeout:    timeout,
	}
}

// Start runs the background ticker loop until ctx is cancelled.
func (w *FailoverWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	log.Printf("[FailoverWorker] started (poll_interval=%v, stock_timeout=%v)", w.interval, w.timeout)

	for {
		select {
		case <-ctx.Done():
			log.Println("[FailoverWorker] stopped cleanly")
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// RunOnce executes a single failover sweep over timed-out CHECKING_STOCK orders.
func (w *FailoverWorker) RunOnce(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	timedOutOrders, err := w.repo.GetTimedOutCheckingStockOrders(tickCtx, w.timeout)
	if err != nil {
		log.Printf("[FailoverWorker] query timed-out orders error: %v", err)
		return
	}

	for i := range timedOutOrders {
		order := timedOutOrders[i]

		if order.CurrentSupplierGroupID.Valid {
			elapsed := w.timeout.Seconds()
			if order.StockCheckedAt.Valid {
				if actual := time.Since(order.StockCheckedAt.Time).Seconds(); actual > elapsed {
					elapsed = actual
				}
			}
			if err := w.repo.LogSupplierResponse(
				tickCtx,
				order.CurrentSupplierGroupID.Int64,
				"",
				order.ID,
				database.ResponseTimeout,
				elapsed,
			); err != nil {
				log.Printf("[FailoverWorker] failed to log timeout for order %s: %v", order.OrderCode, err)
			}
		}

		log.Printf("[FailoverWorker] order %s timed out on group %d; failing over to next ranked supplier group",
			order.OrderCode, order.CurrentSupplierGroupID.Int64)

		if err := w.dispatcher.DispatchStockCheckToNextGroup(tickCtx, &order); err != nil {
			log.Printf("[FailoverWorker] failover dispatch error for order %s: %v", order.OrderCode, err)
		}
	}
}
