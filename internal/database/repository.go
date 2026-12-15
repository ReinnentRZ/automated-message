package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Order state machine constants.
const (
	StatusValidatingForm      = "VALIDATING_FORM"
	StatusCheckingStock       = "CHECKING_STOCK"
	StatusAwaitingCustPayment = "AWAITING_CUST_PAYMENT"
	StatusVerifyingPayment    = "VERIFYING_PAYMENT"
	StatusDMAdminOrdered      = "DM_ADMIN_ORDERED"
	StatusAwaitingManualPay   = "AWAITING_MANUAL_PAY"
	StatusAwaitingDelivery    = "AWAITING_DELIVERY"
	StatusCompleted           = "COMPLETED"
	StatusOutOfStock          = "OUT_OF_STOCK"
	StatusCancelled           = "CANCELLED"
)

// Supplier response log types.
const (
	ResponseReady   = "READY"
	ResponseEmpty   = "EMPTY"
	ResponseTrouble = "TROUBLE"
	ResponseTimeout = "TIMEOUT"
)

var ErrNotFound = errors.New("record not found")

type Product struct {
	ID          int64
	AppName     string
	Duration    string
	AccountType string
	SellPrice   int64
	CostPrice   int64
	IsActive    bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type SupplierGroup struct {
	ID             int64
	GroupJID       string
	Name           string
	BasePriority   int
	IsActive       bool
	AvgResponseSec float64
	SampleCount    int
	CreatedAt      time.Time
}

type SupplierAdmin struct {
	ID              int64
	AdminJID        string
	Name            string
	SupplierGroupID sql.NullInt64
	ActiveOrderID   sql.NullInt64
	IsActive        bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type Order struct {
	ID                     int64
	OrderCode              string
	CustomerJID            string
	ProductID              sql.NullInt64
	AppName                string
	CustomerPhone          string
	CustomerEmail          string
	Duration               string
	AccountType            string
	LoginLocation          string
	DeviceBrand            string
	SellPrice              int64
	CostPrice              int64
	Status                 string
	CurrentSupplierGroupID sql.NullInt64
	TriedGroupIDs          string
	StockCheckedAt         sql.NullTime
	TargetAdminJID         string
	DeliveredEmail         string
	DeliveredPassword      string
	DeliveredNotes         string
	Notes                  string
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type DailyRecap struct {
	Date             string
	TotalOrdersCount int
	CompletedCount   int
	PendingCount     int
	OutOfStockCount  int
	CancelledCount   int
	TotalRevenue     int64
	TotalCost        int64
	TotalProfit      int64
}

// CustomerRankEntry summarizes a repeat customer's completed orders within a report period.
type CustomerRankEntry struct {
	CustomerJID   string
	CustomerPhone string
	OrderCount    int
	TotalSpend    int64
	LastOrderAt   time.Time
}

// CustomerLeaderboards holds dual rankings (most frequent buyers and highest spenders).
type CustomerLeaderboards struct {
	ByFrequency []CustomerRankEntry
	BySpend     []CustomerRankEntry
}

type Repository struct {
	db           *sql.DB
	botSentCache sync.Map // messageID -> time.Time (5-minute fast in-memory TTL cache)
}

func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) DB() *sql.DB {
	return r.db
}

// --- Products ---

func (r *Repository) FindProduct(ctx context.Context, appName, duration, accountType string) (*Product, error) {
	appName = strings.TrimSpace(appName)
	duration = strings.TrimSpace(duration)
	accountType = strings.TrimSpace(accountType)

	// 1) Exact case-insensitive match first.
	row := r.db.QueryRowContext(ctx, `
		SELECT id, app_name, duration, account_type, sell_price, cost_price, is_active, created_at, updated_at
		FROM products
		WHERE is_active = 1
		  AND LOWER(app_name) = LOWER(?)
		  AND LOWER(duration) = LOWER(?)
		  AND LOWER(account_type) = LOWER(?)
		LIMIT 1
	`, appName, duration, accountType)

	p, err := scanProduct(row)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// 2) Flexible partial match fallback when customer writes slight variations (e.g., "Canva" / "1th").
	row = r.db.QueryRowContext(ctx, `
		SELECT id, app_name, duration, account_type, sell_price, cost_price, is_active, created_at, updated_at
		FROM products
		WHERE is_active = 1
		  AND (LOWER(app_name) LIKE '%' || LOWER(?) || '%' OR LOWER(?) LIKE '%' || LOWER(app_name) || '%')
		  AND (? = '' OR LOWER(duration) LIKE '%' || LOWER(?) || '%')
		  AND (? = '' OR LOWER(account_type) LIKE '%' || LOWER(?) || '%')
		ORDER BY id ASC
		LIMIT 1
	`, appName, appName, duration, duration, accountType, accountType)

	p, err = scanProduct(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func (r *Repository) ListActiveProducts(ctx context.Context) ([]Product, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, app_name, duration, account_type, sell_price, cost_price, is_active, created_at, updated_at
		FROM products
		WHERE is_active = 1
		ORDER BY app_name ASC, sell_price ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []Product
	for rows.Next() {
		var p Product
		var isActive int
		if err := rows.Scan(
			&p.ID, &p.AppName, &p.Duration, &p.AccountType,
			&p.SellPrice, &p.CostPrice, &isActive, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		p.IsActive = isActive == 1
		result = append(result, p)
	}
	return result, rows.Err()
}

// UpsertProduct inserts a new product or updates prices and reactivates an existing variant.
func (r *Repository) UpsertProduct(ctx context.Context, appName, duration, accountType string, sellPrice, costPrice int64) error {
	appName = strings.TrimSpace(appName)
	duration = strings.TrimSpace(duration)
	accountType = strings.TrimSpace(accountType)
	if appName == "" || duration == "" || accountType == "" {
		return fmt.Errorf("appName, duration, and accountType are required")
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO products (app_name, duration, account_type, sell_price, cost_price, is_active, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, CURRENT_TIMESTAMP)
		ON CONFLICT(LOWER(app_name), LOWER(duration), LOWER(account_type)) DO UPDATE SET
			app_name = excluded.app_name,
			duration = excluded.duration,
			account_type = excluded.account_type,
			sell_price = excluded.sell_price,
			cost_price = excluded.cost_price,
			is_active = 1,
			updated_at = CURRENT_TIMESTAMP
	`, appName, duration, accountType, sellPrice, costPrice)
	return err
}

// UpdateProductSellPrice updates the sell_price of an existing product variant.
func (r *Repository) UpdateProductSellPrice(ctx context.Context, appName, duration, accountType string, newSellPrice int64) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE products
		SET sell_price = ?, updated_at = CURRENT_TIMESTAMP
		WHERE LOWER(app_name) = LOWER(?)
		  AND LOWER(duration) = LOWER(?)
		  AND LOWER(account_type) = LOWER(?)
	`, newSellPrice, strings.TrimSpace(appName), strings.TrimSpace(duration), strings.TrimSpace(accountType))
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

// DeactivateProduct marks an active product variant as inactive (is_active = 0).
func (r *Repository) DeactivateProduct(ctx context.Context, appName, duration, accountType string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE products
		SET is_active = 0, updated_at = CURRENT_TIMESTAMP
		WHERE is_active = 1
		  AND LOWER(app_name) = LOWER(?)
		  AND LOWER(duration) = LOWER(?)
		  AND LOWER(account_type) = LOWER(?)
	`, strings.TrimSpace(appName), strings.TrimSpace(duration), strings.TrimSpace(accountType))
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

func scanProduct(row *sql.Row) (*Product, error) {
	var p Product
	var isActive int
	if err := row.Scan(
		&p.ID, &p.AppName, &p.Duration, &p.AccountType,
		&p.SellPrice, &p.CostPrice, &isActive, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	p.IsActive = isActive == 1
	return &p, nil
}

// --- Supplier Groups & Dynamic Ranking ---

// UpsertSupplierGroup registers or updates an active supplier group with its base priority.
func (r *Repository) UpsertSupplierGroup(ctx context.Context, groupJID, name string, basePriority int) error {
	groupJID = strings.TrimSpace(groupJID)
	name = strings.TrimSpace(name)
	if groupJID == "" || name == "" {
		return fmt.Errorf("groupJID and name are required")
	}
	if basePriority <= 0 {
		basePriority = 100
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO supplier_groups (group_jid, name, base_priority, is_active)
		VALUES (?, ?, ?, 1)
		ON CONFLICT(group_jid) DO UPDATE SET
			name = excluded.name,
			base_priority = excluded.base_priority,
			is_active = 1
	`, groupJID, name, basePriority)
	return err
}

func (r *Repository) GetSupplierGroupByJID(ctx context.Context, groupJID string) (*SupplierGroup, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, group_jid, name, base_priority, is_active, created_at
		FROM supplier_groups
		WHERE group_jid = ? AND is_active = 1
		LIMIT 1
	`, groupJID)

	var g SupplierGroup
	var isActive int
	if err := row.Scan(&g.ID, &g.GroupJID, &g.Name, &g.BasePriority, &isActive, &g.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	g.IsActive = isActive == 1
	return &g, nil
}

// GetRankedSupplierGroups returns active supplier groups excluding already-tried IDs,
// dynamically ranked by rolling average admin response time over the past lookbackDays (3-4 days).
func (r *Repository) GetRankedSupplierGroups(ctx context.Context, excludeIDs []int64, lookbackDays int) ([]SupplierGroup, error) {
	if lookbackDays <= 0 {
		lookbackDays = 4
	}

	windowExpr := fmt.Sprintf("-%d days", lookbackDays)
	query := `
		SELECT
			g.id,
			g.group_jid,
			g.name,
			g.base_priority,
			g.is_active,
			g.created_at,
			COALESCE(AVG(l.response_time_seconds), 0) AS avg_rt,
			COUNT(l.id) AS sample_count
		FROM supplier_groups g
		LEFT JOIN supplier_response_logs l
			ON l.supplier_group_id = g.id
			AND l.created_at >= datetime('now', ?)
		WHERE g.is_active = 1
	`
	args := []any{windowExpr}

	if len(excludeIDs) > 0 {
		placeholders := make([]string, len(excludeIDs))
		for i, id := range excludeIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		query += fmt.Sprintf(" AND g.id NOT IN (%s)", strings.Join(placeholders, ","))
	}

	// Groups with recent response logs are ranked by their rolling average response time.
	// Groups without recent logs default to a neutral score (120s + base_priority) so fast
	// proven suppliers stay ahead while slow/timed-out suppliers fall behind untested ones.
	query += `
		GROUP BY g.id, g.group_jid, g.name, g.base_priority, g.is_active, g.created_at
		ORDER BY
			COALESCE(AVG(l.response_time_seconds), 120.0 + g.base_priority) ASC,
			g.base_priority ASC,
			g.id ASC
	`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var groups []SupplierGroup
	for rows.Next() {
		var g SupplierGroup
		var isActive int
		if err := rows.Scan(
			&g.ID, &g.GroupJID, &g.Name, &g.BasePriority, &isActive,
			&g.CreatedAt, &g.AvgResponseSec, &g.SampleCount,
		); err != nil {
			return nil, err
		}
		g.IsActive = isActive == 1
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

// --- Supplier Admins & DM Session Locking ---

func (r *Repository) UpsertSupplierAdmin(ctx context.Context, adminJID, name string, groupID *int64) error {
	var gid any
	if groupID != nil {
		gid = *groupID
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO supplier_admins (admin_jid, name, supplier_group_id, is_active, updated_at)
		VALUES (?, ?, ?, 1, CURRENT_TIMESTAMP)
		ON CONFLICT(admin_jid) DO UPDATE SET
			name = CASE WHEN excluded.name != '' THEN excluded.name ELSE supplier_admins.name END,
			supplier_group_id = COALESCE(excluded.supplier_group_id, supplier_admins.supplier_group_id),
			is_active = 1,
			updated_at = CURRENT_TIMESTAMP
	`, adminJID, name, gid)
	return err
}

func (r *Repository) GetSupplierAdminByJID(ctx context.Context, adminJID string) (*SupplierAdmin, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, admin_jid, name, supplier_group_id, active_order_id, is_active, created_at, updated_at
		FROM supplier_admins
		WHERE admin_jid = ? AND is_active = 1
		LIMIT 1
	`, adminJID)

	var a SupplierAdmin
	var isActive int
	if err := row.Scan(
		&a.ID, &a.AdminJID, &a.Name, &a.SupplierGroupID, &a.ActiveOrderID,
		&isActive, &a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.IsActive = isActive == 1
	return &a, nil
}

// LockAdminSession binds an order to a supplier admin DM so concurrent orders do not collide.
func (r *Repository) LockAdminSession(ctx context.Context, adminJID string, orderID int64) (bool, error) {
	if err := r.UpsertSupplierAdmin(ctx, adminJID, "", nil); err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE supplier_admins
		SET active_order_id = ?, updated_at = CURRENT_TIMESTAMP
		WHERE admin_jid = ?
		  AND (active_order_id IS NULL OR active_order_id = ?)
	`, orderID, adminJID, orderID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

// UnlockAdminSession releases the DM session lock for the given supplier admin.
func (r *Repository) UnlockAdminSession(ctx context.Context, adminJID string, orderID int64) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE supplier_admins
		SET active_order_id = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE admin_jid = ? AND (active_order_id = ? OR ? = 0)
	`, adminJID, orderID, orderID)
	return err
}

func (r *Repository) GetActiveOrderForAdmin(ctx context.Context, adminJID string) (*Order, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT o.id, o.order_code, o.customer_jid, o.product_id, o.app_name,
			o.customer_phone, o.customer_email, o.duration, o.account_type,
			o.login_location, o.device_brand, o.sell_price, o.cost_price,
			o.status, o.current_supplier_group_id, o.tried_group_ids,
			o.stock_checked_at, o.target_admin_jid, o.delivered_email,
			o.delivered_password, o.delivered_notes, o.notes, o.created_at, o.updated_at
		FROM supplier_admins a
		JOIN orders o ON o.id = a.active_order_id
		WHERE a.admin_jid = ?
		  AND o.status IN ('DM_ADMIN_ORDERED', 'AWAITING_MANUAL_PAY', 'AWAITING_DELIVERY')
		LIMIT 1
	`, adminJID)

	o, err := scanOrder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

// --- Orders ---

func (r *Repository) CreateOrder(ctx context.Context, o *Order) error {
	if o.OrderCode == "" {
		o.OrderCode = fmt.Sprintf("AER-%s-%d", time.Now().Format("20060102"), time.Now().UnixNano()%100000)
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO orders (
			order_code, customer_jid, product_id, app_name, customer_phone, customer_email,
			duration, account_type, login_location, device_brand, sell_price, cost_price,
			status, current_supplier_group_id, tried_group_ids, stock_checked_at,
			target_admin_jid, notes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		o.OrderCode, o.CustomerJID, o.ProductID, o.AppName, o.CustomerPhone, o.CustomerEmail,
		o.Duration, o.AccountType, o.LoginLocation, o.DeviceBrand, o.SellPrice, o.CostPrice,
		o.Status, o.CurrentSupplierGroupID, o.TriedGroupIDs, o.StockCheckedAt,
		o.TargetAdminJID, o.Notes,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	o.ID = id
	return nil
}

func (r *Repository) GetOrderByID(ctx context.Context, id int64) (*Order, error) {
	row := r.db.QueryRowContext(ctx, orderSelectBase+` WHERE id = ? LIMIT 1`, id)
	o, err := scanOrder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

func (r *Repository) GetLatestActiveOrderByCustomer(ctx context.Context, customerJID string) (*Order, error) {
	row := r.db.QueryRowContext(ctx, orderSelectBase+`
		WHERE customer_jid = ?
		  AND status NOT IN ('COMPLETED', 'OUT_OF_STOCK', 'CANCELLED')
		ORDER BY id DESC
		LIMIT 1
	`, customerJID)

	o, err := scanOrder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

func (r *Repository) GetCheckingStockOrderByGroup(ctx context.Context, groupID int64) (*Order, error) {
	row := r.db.QueryRowContext(ctx, orderSelectBase+`
		WHERE status = 'CHECKING_STOCK'
		  AND current_supplier_group_id = ?
		ORDER BY stock_checked_at ASC, id ASC
		LIMIT 1
	`, groupID)

	o, err := scanOrder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

func (r *Repository) GetTimedOutCheckingStockOrders(ctx context.Context, timeout time.Duration) ([]Order, error) {
	cutoff := time.Now().UTC().Add(-timeout)
	rows, err := r.db.QueryContext(ctx, orderSelectBase+`
		WHERE status = 'CHECKING_STOCK'
		  AND stock_checked_at IS NOT NULL
		  AND stock_checked_at <= ?
		ORDER BY stock_checked_at ASC
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanOrders(rows)
}

func (r *Repository) UpdateOrderStatus(ctx context.Context, orderID int64, status string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, status, orderID)
	return err
}

// TryTransitionOrderStatus atomically transitions an order from fromStatus to toStatus.
// Returns true if the transition succeeded, or false if the order was already in another state.
func (r *Repository) TryTransitionOrderStatus(ctx context.Context, orderID int64, fromStatus, toStatus string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ?
	`, toStatus, orderID, fromStatus)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

func (r *Repository) AssignOrderToSupplierGroup(ctx context.Context, orderID, groupID int64, triedIDs []int64) error {
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `
		UPDATE orders
		SET status = 'CHECKING_STOCK',
			current_supplier_group_id = ?,
			tried_group_ids = ?,
			stock_checked_at = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, groupID, FormatIDList(triedIDs), now, orderID)
	return err
}

func (r *Repository) AssignOrderTargetAdmin(ctx context.Context, orderID int64, adminJID, status string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE orders
		SET target_admin_jid = ?,
			status = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, adminJID, status, orderID)
	return err
}

func (r *Repository) CompleteOrderDelivery(ctx context.Context, orderID int64, email, password, notes string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE orders
		SET status = 'COMPLETED',
			delivered_email = ?,
			delivered_password = ?,
			delivered_notes = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, email, password, notes, orderID)
	return err
}

func (r *Repository) ListPendingOrders(ctx context.Context) ([]Order, error) {
	rows, err := r.db.QueryContext(ctx, orderSelectBase+`
		WHERE status NOT IN ('COMPLETED', 'OUT_OF_STOCK', 'CANCELLED')
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrders(rows)
}

func (r *Repository) GetDailyRecap(ctx context.Context, day time.Time) (*DailyRecap, error) {
	dateStr := day.Format("2006-01-02")
	recap := &DailyRecap{Date: dateStr}

	row := r.db.QueryRowContext(ctx, `
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status NOT IN ('COMPLETED', 'OUT_OF_STOCK', 'CANCELLED') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'OUT_OF_STOCK' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'CANCELLED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN sell_price ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN cost_price ELSE 0 END), 0)
		FROM orders
		WHERE DATE(created_at, 'localtime') = ?
	`, dateStr)

	if err := row.Scan(
		&recap.TotalOrdersCount,
		&recap.CompletedCount,
		&recap.PendingCount,
		&recap.OutOfStockCount,
		&recap.CancelledCount,
		&recap.TotalRevenue,
		&recap.TotalCost,
	); err != nil {
		return nil, err
	}
	recap.TotalProfit = recap.TotalRevenue - recap.TotalCost
	return recap, nil
}

const sqliteUTCFormat = "2006-01-02 15:04:05"

func parseSQLiteTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{
		sqliteUTCFormat,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05-07:00",
		"2006-01-02T15:04:05Z",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

// GetRecapByRange aggregates order counts and COMPLETED-only revenue/cost/profit in [start, end).
func (r *Repository) GetRecapByRange(ctx context.Context, start, end time.Time) (*DailyRecap, error) {
	recap := &DailyRecap{
		Date: fmt.Sprintf("%s s/d %s", start.Format("2006-01-02"), end.Add(-time.Second).Format("2006-01-02")),
	}
	startUTC := start.UTC().Format(sqliteUTCFormat)
	endUTC := end.UTC().Format(sqliteUTCFormat)

	row := r.db.QueryRowContext(ctx, `
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status NOT IN ('COMPLETED', 'OUT_OF_STOCK', 'CANCELLED') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'OUT_OF_STOCK' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'CANCELLED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN sell_price ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN cost_price ELSE 0 END), 0)
		FROM orders
		WHERE created_at >= ? AND created_at < ?
	`, startUTC, endUTC)

	if err := row.Scan(
		&recap.TotalOrdersCount,
		&recap.CompletedCount,
		&recap.PendingCount,
		&recap.OutOfStockCount,
		&recap.CancelledCount,
		&recap.TotalRevenue,
		&recap.TotalCost,
	); err != nil {
		return nil, err
	}
	recap.TotalProfit = recap.TotalRevenue - recap.TotalCost
	return recap, nil
}

// ListOrdersByRange returns all orders created in [start, end) ordered chronologically.
func (r *Repository) ListOrdersByRange(ctx context.Context, start, end time.Time) ([]Order, error) {
	startUTC := start.UTC().Format(sqliteUTCFormat)
	endUTC := end.UTC().Format(sqliteUTCFormat)

	rows, err := r.db.QueryContext(ctx, orderSelectBase+`
		WHERE created_at >= ? AND created_at < ?
		ORDER BY created_at ASC, id ASC
	`, startUTC, endUTC)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrders(rows)
}

// GetCustomerLeaderboards returns dual Top-N rankings (by completed order count and by total spend)
// for COMPLETED orders within [start, end).
func (r *Repository) GetCustomerLeaderboards(ctx context.Context, start, end time.Time, limit int) (*CustomerLeaderboards, error) {
	if limit <= 0 {
		limit = 10
	}
	startUTC := start.UTC().Format(sqliteUTCFormat)
	endUTC := end.UTC().Format(sqliteUTCFormat)

	queryEntries := func(orderBy string) ([]CustomerRankEntry, error) {
		rows, err := r.db.QueryContext(ctx, `
			SELECT
				customer_jid,
				COALESCE(MAX(NULLIF(TRIM(customer_phone), '')), ''),
				COUNT(1) AS order_count,
				COALESCE(SUM(sell_price), 0) AS total_spend,
				MAX(created_at) AS last_order_at
			FROM orders
			WHERE status = 'COMPLETED'
			  AND created_at >= ? AND created_at < ?
			GROUP BY customer_jid
			ORDER BY `+orderBy+`
			LIMIT ?
		`, startUTC, endUTC, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		var out []CustomerRankEntry
		for rows.Next() {
			var e CustomerRankEntry
			var lastRaw string
			if err := rows.Scan(&e.CustomerJID, &e.CustomerPhone, &e.OrderCount, &e.TotalSpend, &lastRaw); err != nil {
				return nil, err
			}
			e.LastOrderAt = parseSQLiteTimestamp(lastRaw)
			out = append(out, e)
		}
		return out, rows.Err()
	}

	byFreq, err := queryEntries("order_count DESC, total_spend DESC, last_order_at DESC")
	if err != nil {
		return nil, err
	}
	bySpend, err := queryEntries("total_spend DESC, order_count DESC, last_order_at DESC")
	if err != nil {
		return nil, err
	}
	return &CustomerLeaderboards{
		ByFrequency: byFreq,
		BySpend:     bySpend,
	}, nil
}

// GetBotSetting reads a persistent key-value setting from bot_settings.
func (r *Repository) GetBotSetting(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM bot_settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetBotSetting inserts or updates a persistent key-value setting in bot_settings.
func (r *Repository) SetBotSetting(ctx context.Context, key, value string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO bot_settings (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = CURRENT_TIMESTAMP
	`, key, value)
	return err
}

const orderSelectBase = `
	SELECT id, order_code, customer_jid, product_id, app_name,
		customer_phone, customer_email, duration, account_type,
		login_location, device_brand, sell_price, cost_price,
		status, current_supplier_group_id, tried_group_ids,
		stock_checked_at, target_admin_jid, delivered_email,
		delivered_password, delivered_notes, notes, created_at, updated_at
	FROM orders
`

func scanOrder(row *sql.Row) (*Order, error) {
	var o Order
	if err := row.Scan(
		&o.ID, &o.OrderCode, &o.CustomerJID, &o.ProductID, &o.AppName,
		&o.CustomerPhone, &o.CustomerEmail, &o.Duration, &o.AccountType,
		&o.LoginLocation, &o.DeviceBrand, &o.SellPrice, &o.CostPrice,
		&o.Status, &o.CurrentSupplierGroupID, &o.TriedGroupIDs,
		&o.StockCheckedAt, &o.TargetAdminJID, &o.DeliveredEmail,
		&o.DeliveredPassword, &o.DeliveredNotes, &o.Notes, &o.CreatedAt, &o.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &o, nil
}

func scanOrders(rows *sql.Rows) ([]Order, error) {
	var list []Order
	for rows.Next() {
		var o Order
		if err := rows.Scan(
			&o.ID, &o.OrderCode, &o.CustomerJID, &o.ProductID, &o.AppName,
			&o.CustomerPhone, &o.CustomerEmail, &o.Duration, &o.AccountType,
			&o.LoginLocation, &o.DeviceBrand, &o.SellPrice, &o.CostPrice,
			&o.Status, &o.CurrentSupplierGroupID, &o.TriedGroupIDs,
			&o.StockCheckedAt, &o.TargetAdminJID, &o.DeliveredEmail,
			&o.DeliveredPassword, &o.DeliveredNotes, &o.Notes, &o.CreatedAt, &o.UpdatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

// --- Bot Sent Messages (Anti-Collision / Auto-Pause Tracking) ---

const botSentCacheTTL = 5 * time.Minute

// RecordBotSentMessage stores messageID in the 5-minute in-memory sync.Map cache immediately
// (before any network send) and persists it to SQLite bot_sent_messages.
func (r *Repository) RecordBotSentMessage(ctx context.Context, messageID, chatJID string) error {
	if messageID == "" {
		return nil
	}
	r.botSentCache.Store(messageID, time.Now().Add(botSentCacheTTL))
	_, err := r.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO bot_sent_messages (message_id, chat_jid, sent_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
	`, messageID, chatJID)
	return err
}

// IsBotSentMessage checks the fast in-memory sync.Map cache first (avoiding SQLite/network
// race conditions on echoed IsFromMe events), then falls back to SQLite bot_sent_messages.
func (r *Repository) IsBotSentMessage(ctx context.Context, messageID string) (bool, error) {
	if messageID == "" {
		return false, nil
	}
	if expVal, ok := r.botSentCache.Load(messageID); ok {
		if exp, valid := expVal.(time.Time); valid && time.Now().Before(exp) {
			return true, nil
		}
		r.botSentCache.Delete(messageID)
	}
	var count int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM bot_sent_messages WHERE message_id = ?
	`, messageID).Scan(&count)
	return count > 0, err
}

// --- Supplier Response Logs ---

func (r *Repository) LogSupplierResponse(ctx context.Context, groupID int64, adminJID string, orderID int64, responseType string, responseSeconds float64) error {
	if responseSeconds < 0 {
		responseSeconds = 0
	}
	var oid any
	if orderID > 0 {
		oid = orderID
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO supplier_response_logs (supplier_group_id, admin_jid, order_id, response_type, response_time_seconds)
		VALUES (?, ?, ?, ?, ?)
	`, groupID, adminJID, oid, responseType, responseSeconds)
	return err
}

// --- Chat Auto-Pause Management ---

func (r *Repository) PauseChat(ctx context.Context, chatJID string, duration time.Duration, reason string) error {
	until := time.Now().UTC().Add(duration)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO chat_pauses (chat_jid, paused_until, reason, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(chat_jid) DO UPDATE SET
			paused_until = excluded.paused_until,
			reason = excluded.reason,
			updated_at = CURRENT_TIMESTAMP
	`, chatJID, until, reason)
	return err
}

func (r *Repository) IsChatPaused(ctx context.Context, chatJID string) (bool, time.Time, error) {
	var until time.Time
	err := r.db.QueryRowContext(ctx, `
		SELECT paused_until FROM chat_pauses WHERE chat_jid = ? LIMIT 1
	`, chatJID).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	if time.Now().UTC().After(until) {
		_, _ = r.db.ExecContext(ctx, `DELETE FROM chat_pauses WHERE chat_jid = ?`, chatJID)
		return false, time.Time{}, nil
	}
	return true, until, nil
}

func (r *Repository) ResumeChat(ctx context.Context, target string) (int64, error) {
	cleaned := NormalizePhoneTarget(target)
	if cleaned == "" {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM chat_pauses
		WHERE chat_jid = ?
		   OR chat_jid LIKE ? || '@%'
	`, target, cleaned)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// IsReceiptHashUsed reports whether a SHA-256 payment receipt hash was already used.
func (r *Repository) IsReceiptHashUsed(ctx context.Context, receiptHash string) (bool, error) {
	if receiptHash == "" {
		return false, nil
	}
	var count int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM payment_receipt_hashes WHERE receipt_hash = ?
	`, receiptHash).Scan(&count)
	return count > 0, err
}

// ClaimReceiptHash atomically records a SHA-256 payment receipt hash for an order.
// Returns false if the exact receipt image was already claimed by another order (replay attack).
func (r *Repository) ClaimReceiptHash(ctx context.Context, receiptHash string, orderID int64) (bool, error) {
	if receiptHash == "" {
		return false, fmt.Errorf("receiptHash is required")
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO payment_receipt_hashes (receipt_hash, order_id)
		VALUES (?, ?)
	`, receiptHash, orderID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

// --- Helper Functions ---

func ParseIDList(csv string) []int64 {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil
	}
	parts := strings.Split(csv, ",")
	var ids []int64
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if id, err := strconv.ParseInt(p, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func FormatIDList(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	seen := make(map[int64]struct{}, len(ids))
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// NormalizePhoneTarget strips non-digits and converts leading "08..." to "628...".
func NormalizePhoneTarget(input string) string {
	input = strings.TrimSpace(input)
	if idx := strings.Index(input, "@"); idx > 0 {
		input = input[:idx]
	}
	var b strings.Builder
	for _, r := range input {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if strings.HasPrefix(digits, "0") {
		digits = "62" + digits[1:]
	}
	return digits
}
