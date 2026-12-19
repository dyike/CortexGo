package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// WatchItem represents a followed stock or ETF in the user's watchlist.
type WatchItem struct {
	Symbol    string
	Name      string
	Market    string // "CN", "HK", "US", "ETF"
	GroupName string
	CostPrice float64
	Shares    float64
	SortOrder int
	AddedAt   time.Time
}

// ChatSession represents a DeepSeek conversation or multi-agent debate session.
type ChatSession struct {
	ID        string
	Title     string
	Mode      string // "react" | "debate"
	Model     string
	Symbol    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ChatMessage stores a single turn inside a ChatSession.
type ChatMessage struct {
	ID        int64
	SessionID string
	Role      string // "user" | "assistant" | "tool" | "stage"
	Reasoning string
	Content   string
	MetaJSON  string
	CreatedAt time.Time
}

// AlertRule defines a price or technical signal alert for background monitoring.
type AlertRule struct {
	ID        int64
	Symbol    string
	Name      string
	Kind      string // "price_above" | "price_below" | "pct_above" | "pct_below" | "signal_resonance"
	Threshold float64
	Enabled   bool
	LastFired *time.Time
	CreatedAt time.Time
}

// SignalLog records a triggered alert or technical signal.
type SignalLog struct {
	ID        int64
	Symbol    string
	Name      string
	Direction string // "buy" | "sell" | "alert"
	Title     string
	Detail    string
	Price     float64
	CreatedAt time.Time
}

// ReviewReport stores a DeepSeek-generated morning strategy or daily review.
type ReviewReport struct {
	ID         int64
	ReportDate string // YYYY-MM-DD
	Kind       string // "morning" | "daily"
	Title      string
	Content    string
	Model      string
	CreatedAt  time.Time
}

// DB wraps a pure-Go SQLite connection.
type DB struct {
	sql *sql.DB
}

// Open opens (or creates) the SQLite database at dbPath and runs migrations.
func Open(dbPath string) (*DB, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	}
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	conn.SetMaxOpenConns(1)

	db := &DB{sql: conn}
	if err := db.migrate(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := db.seedDefaults(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return db, nil
}

// Close closes the underlying database.
func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

func (d *DB) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS watchlist_items (
			symbol TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			market TEXT NOT NULL DEFAULT 'CN',
			group_name TEXT NOT NULL DEFAULT '默认自选',
			cost_price REAL NOT NULL DEFAULT 0,
			shares REAL NOT NULL DEFAULT 0,
			sort_order INTEGER NOT NULL DEFAULT 0,
			added_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS chat_sessions (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT 'react',
			model TEXT NOT NULL DEFAULT '',
			symbol TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS chat_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			reasoning TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			meta_json TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			FOREIGN KEY(session_id) REFERENCES chat_sessions(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_chat_messages_session ON chat_messages(session_id, id);`,
		`CREATE TABLE IF NOT EXISTS alert_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			threshold REAL NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_fired INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS signal_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL,
			direction TEXT NOT NULL,
			title TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			price REAL NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_signal_logs_time ON signal_logs(created_at DESC);`,
		`CREATE TABLE IF NOT EXISTS review_reports (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			report_date TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_review_reports_date ON review_reports(report_date DESC, kind);`,
	}
	for _, s := range stmts {
		if _, err := d.sql.Exec(s); err != nil {
			return fmt.Errorf("migrate sqlite: %w", err)
		}
	}
	if err := d.migrateExtended(); err != nil {
		return err
	}
	if err := d.migratePortfolio(); err != nil {
		return err
	}
	return d.migrateLiveTrade()
}

func (d *DB) seedDefaults() error {
	var count int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM watchlist_items`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	now := time.Now().Unix()
	defaults := []WatchItem{
		{Symbol: "sh600519", Name: "贵州茅台", Market: "CN", GroupName: "默认自选", SortOrder: 1},
		{Symbol: "sz300750", Name: "宁德时代", Market: "CN", GroupName: "默认自选", SortOrder: 2},
		{Symbol: "sh601318", Name: "中国平安", Market: "CN", GroupName: "默认自选", SortOrder: 3},
		{Symbol: "sh510300", Name: "沪深300ETF", Market: "ETF", GroupName: "默认自选", SortOrder: 4},
		{Symbol: "hk00700", Name: "腾讯控股", Market: "HK", GroupName: "默认自选", SortOrder: 5},
		{Symbol: "hk09988", Name: "阿里巴巴-W", Market: "HK", GroupName: "默认自选", SortOrder: 6},
		{Symbol: "usNVDA", Name: "英伟达", Market: "US", GroupName: "默认自选", SortOrder: 7},
		{Symbol: "usAAPL", Name: "苹果", Market: "US", GroupName: "默认自选", SortOrder: 8},
	}
	for _, item := range defaults {
		_, err := d.sql.Exec(
			`INSERT OR IGNORE INTO watchlist_items(symbol, name, market, group_name, cost_price, shares, sort_order, added_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			item.Symbol, item.Name, item.Market, item.GroupName, item.CostPrice, item.Shares, item.SortOrder, now,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

// ListWatchlist returns all watchlist items ordered by sort_order, added_at.
func (d *DB) ListWatchlist() ([]WatchItem, error) {
	rows, err := d.sql.Query(`
		SELECT symbol, name, market, group_name, cost_price, shares, sort_order, added_at
		FROM watchlist_items
		ORDER BY sort_order ASC, added_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []WatchItem
	for rows.Next() {
		var it WatchItem
		var addedAt int64
		if err := rows.Scan(&it.Symbol, &it.Name, &it.Market, &it.GroupName, &it.CostPrice, &it.Shares, &it.SortOrder, &addedAt); err != nil {
			return nil, err
		}
		it.AddedAt = time.Unix(addedAt, 0)
		items = append(items, it)
	}
	return items, rows.Err()
}

// UpsertWatchItem adds or updates a watchlist item.
func (d *DB) UpsertWatchItem(item WatchItem) error {
	if item.GroupName == "" {
		item.GroupName = "默认自选"
	}
	if item.Market == "" {
		item.Market = "CN"
	}
	addedAt := item.AddedAt.Unix()
	if item.AddedAt.IsZero() {
		addedAt = time.Now().Unix()
	}
	_, err := d.sql.Exec(`
		INSERT INTO watchlist_items(symbol, name, market, group_name, cost_price, shares, sort_order, added_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(symbol) DO UPDATE SET
			name = excluded.name,
			market = excluded.market,
			group_name = excluded.group_name,
			cost_price = excluded.cost_price,
			shares = excluded.shares,
			sort_order = excluded.sort_order
	`, item.Symbol, item.Name, item.Market, item.GroupName, item.CostPrice, item.Shares, item.SortOrder, addedAt)
	return err
}

// DeleteWatchItem removes a symbol from the watchlist.
func (d *DB) DeleteWatchItem(symbol string) error {
	_, err := d.sql.Exec(`DELETE FROM watchlist_items WHERE symbol = ?`, symbol)
	return err
}

// SaveChatSession creates or updates a chat session header.
func (d *DB) SaveChatSession(s ChatSession) error {
	now := time.Now().Unix()
	created := s.CreatedAt.Unix()
	if s.CreatedAt.IsZero() {
		created = now
	}
	updated := s.UpdatedAt.Unix()
	if s.UpdatedAt.IsZero() {
		updated = now
	}
	_, err := d.sql.Exec(`
		INSERT INTO chat_sessions(id, title, mode, model, symbol, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			mode = excluded.mode,
			model = excluded.model,
			symbol = excluded.symbol,
			updated_at = excluded.updated_at
	`, s.ID, s.Title, s.Mode, s.Model, s.Symbol, created, updated)
	return err
}

// ListChatSessions returns sessions sorted by most recently updated.
func (d *DB) ListChatSessions(limit int) ([]ChatSession, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(`
		SELECT id, title, mode, model, symbol, created_at, updated_at
		FROM chat_sessions
		ORDER BY updated_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ChatSession
	for rows.Next() {
		var s ChatSession
		var cAt, uAt int64
		if err := rows.Scan(&s.ID, &s.Title, &s.Mode, &s.Model, &s.Symbol, &cAt, &uAt); err != nil {
			return nil, err
		}
		s.CreatedAt = time.Unix(cAt, 0)
		s.UpdatedAt = time.Unix(uAt, 0)
		out = append(out, s)
	}
	return out, rows.Err()
}

// AppendChatMessage inserts a message into a chat session.
func (d *DB) AppendChatMessage(msg ChatMessage) (int64, error) {
	created := msg.CreatedAt.Unix()
	if msg.CreatedAt.IsZero() {
		created = time.Now().Unix()
	}
	res, err := d.sql.Exec(`
		INSERT INTO chat_messages(session_id, role, reasoning, content, meta_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, msg.SessionID, msg.Role, msg.Reasoning, msg.Content, msg.MetaJSON, created)
	if err != nil {
		return 0, err
	}
	_, _ = d.sql.Exec(`UPDATE chat_sessions SET updated_at = ? WHERE id = ?`, created, msg.SessionID)
	return res.LastInsertId()
}

// ListChatMessages returns all messages for a session in chronological order.
func (d *DB) ListChatMessages(sessionID string) ([]ChatMessage, error) {
	rows, err := d.sql.Query(`
		SELECT id, session_id, role, reasoning, content, meta_json, created_at
		FROM chat_messages
		WHERE session_id = ?
		ORDER BY id ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var cAt int64
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &m.Reasoning, &m.Content, &m.MetaJSON, &cAt); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(cAt, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteChatSession deletes a session and its messages.
func (d *DB) DeleteChatSession(sessionID string) error {
	_, err := d.sql.Exec(`DELETE FROM chat_sessions WHERE id = ?`, sessionID)
	return err
}
