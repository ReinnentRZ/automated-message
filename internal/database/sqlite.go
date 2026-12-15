package database

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

// Open initializes the SQLite database in WAL mode (or in-memory when dbPath is ":memory:"),
// runs auto-migrations, and seeds sample catalog data idempotently.
func Open(dbPath string) (*sql.DB, error) {
	var dsn string
	if dbPath == ":memory:" {
		dsn = ":memory:"
	} else {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create database directory %q: %w", dir, err)
			}
		}
		dsn = fmt.Sprintf("file:%s?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000&_synchronous=NORMAL", dbPath)
	}

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}

	// Single writer pool prevents SQLITE_BUSY under concurrent WhatsApp event handlers.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite database: %w", err)
	}

	if err := configurePragmas(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := seed(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

func configurePragmas(db *sql.DB) error {
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}
	return nil
}

func migrate(db *sql.DB) error {
	schema := `
CREATE TABLE IF NOT EXISTS products (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	app_name TEXT NOT NULL,
	duration TEXT NOT NULL,
	account_type TEXT NOT NULL,
	sell_price INTEGER NOT NULL,
	cost_price INTEGER NOT NULL,
	is_active INTEGER NOT NULL DEFAULT 1,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_products_unique_variant
ON products (LOWER(app_name), LOWER(duration), LOWER(account_type));

CREATE TABLE IF NOT EXISTS supplier_groups (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	group_jid TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	base_priority INTEGER NOT NULL DEFAULT 100,
	is_active INTEGER NOT NULL DEFAULT 1,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS orders (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	order_code TEXT NOT NULL UNIQUE,
	customer_jid TEXT NOT NULL,
	product_id INTEGER REFERENCES products(id) ON DELETE SET NULL,
	app_name TEXT NOT NULL,
	customer_phone TEXT NOT NULL DEFAULT '',
	customer_email TEXT NOT NULL DEFAULT '',
	duration TEXT NOT NULL DEFAULT '',
	account_type TEXT NOT NULL DEFAULT '',
	login_location TEXT NOT NULL DEFAULT '',
	device_brand TEXT NOT NULL DEFAULT '',
	sell_price INTEGER NOT NULL DEFAULT 0,
	cost_price INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL CHECK (status IN (
		'VALIDATING_FORM',
		'CHECKING_STOCK',
		'AWAITING_CUST_PAYMENT',
		'VERIFYING_PAYMENT',
		'DM_ADMIN_ORDERED',
		'AWAITING_MANUAL_PAY',
		'AWAITING_DELIVERY',
		'COMPLETED',
		'OUT_OF_STOCK',
		'CANCELLED'
	)),
	current_supplier_group_id INTEGER REFERENCES supplier_groups(id) ON DELETE SET NULL,
	tried_group_ids TEXT NOT NULL DEFAULT '',
	stock_checked_at DATETIME,
	target_admin_jid TEXT NOT NULL DEFAULT '',
	delivered_email TEXT NOT NULL DEFAULT '',
	delivered_password TEXT NOT NULL DEFAULT '',
	delivered_notes TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_orders_customer_status ON orders (customer_jid, status);
CREATE INDEX IF NOT EXISTS idx_orders_status_stock_checked ON orders (status, stock_checked_at);
CREATE INDEX IF NOT EXISTS idx_orders_target_admin ON orders (target_admin_jid, status);

CREATE TABLE IF NOT EXISTS supplier_admins (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	admin_jid TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL DEFAULT '',
	supplier_group_id INTEGER REFERENCES supplier_groups(id) ON DELETE SET NULL,
	active_order_id INTEGER REFERENCES orders(id) ON DELETE SET NULL,
	is_active INTEGER NOT NULL DEFAULT 1,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_supplier_admins_active_order ON supplier_admins (active_order_id);

CREATE TABLE IF NOT EXISTS bot_sent_messages (
	message_id TEXT PRIMARY KEY,
	chat_jid TEXT NOT NULL,
	sent_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_bot_sent_messages_sent_at ON bot_sent_messages (sent_at);

CREATE TABLE IF NOT EXISTS supplier_response_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	supplier_group_id INTEGER NOT NULL REFERENCES supplier_groups(id) ON DELETE CASCADE,
	admin_jid TEXT NOT NULL DEFAULT '',
	order_id INTEGER REFERENCES orders(id) ON DELETE SET NULL,
	response_type TEXT NOT NULL CHECK (response_type IN ('READY', 'EMPTY', 'TROUBLE', 'TIMEOUT')),
	response_time_seconds REAL NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_supplier_logs_group_created
ON supplier_response_logs (supplier_group_id, created_at);

CREATE TABLE IF NOT EXISTS chat_pauses (
	chat_jid TEXT PRIMARY KEY,
	paused_until DATETIME NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS payment_receipt_hashes (
	receipt_hash TEXT PRIMARY KEY,
	order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS bot_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("run database migrations: %w", err)
	}
	return nil
}

type seedProduct struct {
	AppName     string
	Duration    string
	AccountType string
	SellPrice   int64
}

var initialCatalog = []seedProduct{
	// 1. Canva Prem
	{"Canva Prem", "1 Hari", "Member", 2000},
	{"Canva Prem", "3 Hari", "Member", 4000},
	{"Canva Prem", "7 Hari", "Member", 6000},
	{"Canva Prem", "1 Bulan", "Member", 10000},
	{"Canva Prem", "2 Bulan", "Member", 12000},
	{"Canva Prem", "3 Bulan", "Member", 15000},
	{"Canva Prem", "4 Bulan", "Member", 18000},
	{"Canva Prem", "5 Bulan", "Member", 22000},
	{"Canva Prem", "6 Bulan", "Member", 25000},
	{"Canva Prem", "1 Tahun", "Member", 35000},
	{"Canva Prem", "1 Hari", "Designer", 4000},
	{"Canva Prem", "3 Hari", "Designer", 6000},
	{"Canva Prem", "7 Hari", "Designer", 8000},
	{"Canva Prem", "1 Bulan", "Designer", 12000},
	{"Canva Prem", "2 Bulan", "Designer", 14000},
	{"Canva Prem", "3 Bulan", "Designer", 17000},
	{"Canva Prem", "4 Bulan", "Designer", 20000},
	{"Canva Prem", "5 Bulan", "Designer", 24000},
	{"Canva Prem", "6 Bulan", "Designer", 27000},
	{"Canva Prem", "1 Tahun", "Designer", 37000},

	// 2. Picsart
	{"Picsart", "1 Hari", "Sharing", 4000},
	{"Picsart", "3 Hari", "Sharing", 5000},
	{"Picsart", "7 Hari", "Sharing", 6000},
	{"Picsart", "1 Bulan", "Sharing", 12000},
	{"Picsart", "1 Hari", "Private", 6000},
	{"Picsart", "3 Hari", "Private", 7000},
	{"Picsart", "7 Hari", "Private", 8000},
	{"Picsart", "1 Bulan", "Private", 15000},

	// 3. Netflix
	{"Netflix", "1 Hari", "Sharing 1p1u", 5000},
	{"Netflix", "2 Hari", "Sharing 1p1u", 7000},
	{"Netflix", "3 Hari", "Sharing 1p1u", 9000},
	{"Netflix", "5 Hari", "Sharing 1p1u", 11000},
	{"Netflix", "7 Hari", "Sharing 1p1u", 16000},
	{"Netflix", "1 Bulan", "Sharing 1p1u", 42000},
	{"Netflix", "2 Bulan", "Sharing 1p1u", 82000},
	{"Netflix", "3 Bulan", "Sharing 1p1u", 125000},
	{"Netflix", "1 Bulan", "Sharing 1p2u", 26000},
	{"Netflix", "2 Bulan", "Sharing 1p2u", 50000},
	{"Netflix", "3 Bulan", "Sharing 1p2u", 80000},
	{"Netflix", "1 Bulan", "Semi Private", 52000},
	{"Netflix", "1 Bulan", "Private", 210000},

	// 4. Vidio Platinum
	{"Vidio Platinum", "1 Bulan", "Sharing Mobile", 20000},
	{"Vidio Platinum", "1 Bulan", "Sharing TV Only", 15000},
	{"Vidio Platinum", "1 Bulan", "Sharing All Device", 30000},
	{"Vidio Platinum", "1 Bulan", "Private Mobile", 35000},
	{"Vidio Platinum", "1 Bulan", "Private All Device", 50000},
	{"Vidio Platinum", "1 Tahun", "Private TV Only", 40000},

	// 5. Disney
	{"Disney", "1 Hari", "Plan Basic", 5000},
	{"Disney", "3 Hari", "Plan Basic", 10000},
	{"Disney", "7 Hari", "Plan Basic", 18000},
	{"Disney", "1 Bulan", "Plan Basic", 32000},
	{"Disney", "1 Hari", "Plan Premium", 7000},
	{"Disney", "3 Hari", "Plan Premium", 11000},
	{"Disney", "7 Hari", "Plan Premium", 19000},
	{"Disney", "1 Bulan", "Plan Premium (6u)", 30000},
	{"Disney", "1 Bulan", "Plan Premium (5u)", 36000},
	{"Disney", "1 Bulan", "Plan Premium (4u)", 43000},
	{"Disney", "1 Bulan", "Plan Premium (3u)", 52000},

	// 6. Viu Prem
	{"Viu Prem", "1 Bulan", "Private Biasa", 10000},
	{"Viu Prem", "1 Bulan", "Viu+", 20000},
	{"Viu Prem", "1 Hari", "Anti Limit", 3000},
	{"Viu Prem", "3 Hari", "Anti Limit", 4000},
	{"Viu Prem", "7 Hari", "Anti Limit", 6000},
	{"Viu Prem", "1 Bulan", "Anti Limit", 12000},
	{"Viu Prem", "2 Bulan", "Anti Limit", 15000},
	{"Viu Prem", "3 Bulan", "Anti Limit", 18000},
	{"Viu Prem", "6 Bulan", "Anti Limit", 28000},
	{"Viu Prem", "1 Tahun", "Anti Limit", 38000},

	// 7. CapCut
	{"CapCut", "1 Hari", "Sharing", 8000},
	{"CapCut", "3 Hari", "Sharing", 10000},
	{"CapCut", "5 Hari", "Sharing", 12000},
	{"CapCut", "7 Hari", "Sharing", 15000},
	{"CapCut", "1 Bulan", "Sharing", 50000},
	{"CapCut", "1 Hari", "Private", 13000},
	{"CapCut", "3 Hari", "Private", 15000},
	{"CapCut", "5 Hari", "Private", 17000},
	{"CapCut", "7 Hari", "Private", 25000},
	{"CapCut", "1 Bulan", "Private", 65000},

	// 8. Prime
	{"Prime", "1 Hari", "Sharing", 4000},
	{"Prime", "3 Hari", "Sharing", 8000},
	{"Prime", "7 Hari", "Sharing", 11000},
	{"Prime", "1 Bulan", "Sharing (3u)", 18000},
	{"Prime", "1 Bulan", "Sharing (2u)", 23000},
	{"Prime", "1 Bulan", "Private (gar lock 1x)", 33000},
	{"Prime", "1 Bulan", "Private (gar lock,bf,hold)", 40000},

	// 9. iQIYI
	{"iQIYI", "1 Bulan", "Sharing Standar", 10000},
	{"iQIYI", "3 Bulan", "Sharing Standar", 13000},
	{"iQIYI", "1 Tahun", "Sharing Standar", 20000},
	{"iQIYI", "1 Bulan", "Sharing Premium", 12000},
	{"iQIYI", "1 Bulan", "Sharing Premium Anlim", 18000},
	{"iQIYI", "3 Bulan", "Sharing Premium", 25000},
	{"iQIYI", "1 Tahun", "Sharing Premium", 35000},
	{"iQIYI", "1 Bulan", "Private Std", 36000},
	{"iQIYI", "1 Bulan", "Private Anlim", 40000},

	// 10. LokLok
	{"LokLok", "1 Bulan", "Sharing Basic", 23000},
	{"LokLok", "1 Bulan", "Sharing Standar", 28000},
	{"LokLok", "1 Bulan", "Private Dasar", 73000},
	{"LokLok", "1 Bulan", "Private Std", 95000},

	// 11. WeTV
	{"WeTV", "1 Bulan", "Sharing", 12000},
	{"WeTV", "3 Bulan", "Sharing", 22000},
	{"WeTV", "1 Bulan", "Private", 35000},
	{"WeTV", "3 Bulan", "Private", 80000},

	// 12. HBO
	{"HBO", "1 Hari", "Sharing Plan Ultimate Anlim", 6000},
	{"HBO", "3 Hari", "Sharing Plan Ultimate Anlim", 11000},
	{"HBO", "7 Hari", "Sharing Plan Ultimate Anlim", 19000},
	{"HBO", "1 Bulan", "Sharing Plan Ultimate", 28000},
	{"HBO", "1 Hari", "Sharing Plan Std Anlim", 5000},
	{"HBO", "3 Hari", "Sharing Plan Std Anlim", 9000},
	{"HBO", "7 Hari", "Sharing Plan Std Anlim", 17000},
	{"HBO", "1 Bulan", "Sharing Plan Std", 25000},
	{"HBO", "1 Hari", "Private Plan Std", 9000},
	{"HBO", "3 Hari", "Private Plan Std", 14000},
	{"HBO", "7 Hari", "Private Plan Std", 25000},
	{"HBO", "1 Bulan", "Private Plan Std", 100000},
	{"HBO", "1 Bulan", "Private Plan Ultimate", 125000},
}

func seed(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin seed transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
INSERT OR IGNORE INTO products (app_name, duration, account_type, sell_price, cost_price, is_active)
VALUES (?, ?, ?, ?, 0, 1);
`)
	if err != nil {
		return fmt.Errorf("prepare seed product statement: %w", err)
	}
	defer stmt.Close()

	for _, p := range initialCatalog {
		if _, err := stmt.Exec(p.AppName, p.Duration, p.AccountType, p.SellPrice); err != nil {
			return fmt.Errorf("seed product %s (%s - %s): %w", p.AppName, p.Duration, p.AccountType, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit seed transaction: %w", err)
	}
	return nil
}
