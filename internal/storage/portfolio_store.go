package storage

import (
	"database/sql"
	"fmt"
	"time"
)

// PaperAccount represents a simulated trading account ledger.
type PaperAccount struct {
	ID          int64
	Name        string
	InitialCash float64
	Cash        float64
	CreatedAt   time.Time
}

// PaperPosition holds an open position in a PaperAccount.
type PaperPosition struct {
	AccountID     int64
	Symbol        string
	Name          string
	Market        string
	Shares        float64
	AvgCost       float64
	HighWaterMark float64
	LastBuyDate   string // YYYY-MM-DD (used for A-share T+1 check)
	UpdatedAt     time.Time
}

// PaperTrade records a filled buy or sell order (simulated or imported from broker statement).
type PaperTrade struct {
	ID          int64
	AccountID   int64
	Symbol      string
	Name        string
	Market      string
	Side        string // "buy" | "sell"
	Price       float64
	Shares      float64
	Amount      float64
	Commission  float64
	StampDuty   float64
	RealizedPnL float64
	HoldDays    int
	Strategy    string // e.g. "resonance", "manual", "ai_debate", "imported"
	Reason      string
	PlanID      int64
	TradedAt    time.Time
}

// PaperNAVSnapshot records daily portfolio equity for drawdown & curve tracking.
type PaperNAVSnapshot struct {
	AccountID   int64
	NavDate     string // YYYY-MM-DD
	Equity      float64
	Cash        float64
	MarketValue float64
	DailyPnL    float64
	DrawdownPct float64
}

func (d *DB) migratePortfolio() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS paper_accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			initial_cash REAL NOT NULL DEFAULT 100000,
			cash REAL NOT NULL DEFAULT 100000,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS paper_positions (
			account_id INTEGER NOT NULL,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			market TEXT NOT NULL DEFAULT 'CN',
			shares REAL NOT NULL DEFAULT 0,
			avg_cost REAL NOT NULL DEFAULT 0,
			high_water_mark REAL NOT NULL DEFAULT 0,
			last_buy_date TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, symbol),
			FOREIGN KEY(account_id) REFERENCES paper_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS paper_trades (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			market TEXT NOT NULL DEFAULT 'CN',
			side TEXT NOT NULL,
			price REAL NOT NULL,
			shares REAL NOT NULL,
			amount REAL NOT NULL,
			commission REAL NOT NULL DEFAULT 0,
			stamp_duty REAL NOT NULL DEFAULT 0,
			realized_pnl REAL NOT NULL DEFAULT 0,
			hold_days INTEGER NOT NULL DEFAULT 0,
			strategy TEXT NOT NULL DEFAULT 'manual',
			reason TEXT NOT NULL DEFAULT '',
			plan_id INTEGER NOT NULL DEFAULT 0,
			traded_at INTEGER NOT NULL,
			FOREIGN KEY(account_id) REFERENCES paper_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_paper_trades_acc_time ON paper_trades(account_id, traded_at DESC);`,
		`CREATE TABLE IF NOT EXISTS paper_nav_snapshots (
			account_id INTEGER NOT NULL,
			nav_date TEXT NOT NULL,
			equity REAL NOT NULL,
			cash REAL NOT NULL,
			market_value REAL NOT NULL,
			daily_pnl REAL NOT NULL DEFAULT 0,
			drawdown_pct REAL NOT NULL DEFAULT 0,
			PRIMARY KEY (account_id, nav_date),
			FOREIGN KEY(account_id) REFERENCES paper_accounts(id) ON DELETE CASCADE
		);`,
	}
	for _, s := range stmts {
		if _, err := d.sql.Exec(s); err != nil {
			return fmt.Errorf("migrate portfolio sqlite: %w", err)
		}
	}
	// Seed default paper account (100,000 RMB) if none exists.
	_, err := d.sql.Exec(
		`INSERT OR IGNORE INTO paper_accounts(name, initial_cash, cash, created_at) VALUES (?, ?, ?, ?)`,
		"默认模拟账户", 100000.0, 100000.0, time.Now().Unix(),
	)
	return err
}

// GetDefaultPaperAccount returns the default paper trading account.
func (d *DB) GetDefaultPaperAccount() (PaperAccount, error) {
	var acc PaperAccount
	var createdAt int64
	err := d.sql.QueryRow(`
		SELECT id, name, initial_cash, cash, created_at
		FROM paper_accounts
		ORDER BY id ASC
		LIMIT 1
	`).Scan(&acc.ID, &acc.Name, &acc.InitialCash, &acc.Cash, &createdAt)
	if err != nil {
		return PaperAccount{}, err
	}
	acc.CreatedAt = time.Unix(createdAt, 0)
	return acc, nil
}

// ResetPaperAccount resets a paper account's cash and wipes its positions, trades, and NAV snapshots.
func (d *DB) ResetPaperAccount(accountID int64, initialCash float64) error {
	if initialCash <= 0 {
		initialCash = 100000
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM paper_positions WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM paper_trades WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM paper_nav_snapshots WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE paper_accounts SET initial_cash = ?, cash = ? WHERE id = ?`, initialCash, initialCash, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdatePaperCash updates available cash for a paper account.
func (d *DB) UpdatePaperCash(accountID int64, cash float64) error {
	_, err := d.sql.Exec(`UPDATE paper_accounts SET cash = ? WHERE id = ?`, cash, accountID)
	return err
}

// ListPaperPositions returns all open positions (shares > 0) for an account.
func (d *DB) ListPaperPositions(accountID int64) ([]PaperPosition, error) {
	rows, err := d.sql.Query(`
		SELECT account_id, symbol, name, market, shares, avg_cost, high_water_mark, last_buy_date, updated_at
		FROM paper_positions
		WHERE account_id = ? AND shares > 0
		ORDER BY updated_at DESC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PaperPosition
	for rows.Next() {
		var p PaperPosition
		var updatedAt int64
		if err := rows.Scan(&p.AccountID, &p.Symbol, &p.Name, &p.Market, &p.Shares, &p.AvgCost, &p.HighWaterMark, &p.LastBuyDate, &updatedAt); err != nil {
			return nil, err
		}
		p.UpdatedAt = time.Unix(updatedAt, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPaperPosition fetches a single open position if present.
func (d *DB) GetPaperPosition(accountID int64, symbol string) (PaperPosition, bool, error) {
	var p PaperPosition
	var updatedAt int64
	err := d.sql.QueryRow(`
		SELECT account_id, symbol, name, market, shares, avg_cost, high_water_mark, last_buy_date, updated_at
		FROM paper_positions
		WHERE account_id = ? AND symbol = ?
	`, accountID, symbol).Scan(&p.AccountID, &p.Symbol, &p.Name, &p.Market, &p.Shares, &p.AvgCost, &p.HighWaterMark, &p.LastBuyDate, &updatedAt)
	if err == sql.ErrNoRows {
		return PaperPosition{}, false, nil
	}
	if err != nil {
		return PaperPosition{}, false, err
	}
	p.UpdatedAt = time.Unix(updatedAt, 0)
	return p, true, nil
}

// UpsertPaperPosition saves or deletes (when shares <= 0) a position.
func (d *DB) UpsertPaperPosition(p PaperPosition) error {
	if p.Shares <= 1e-6 {
		_, err := d.sql.Exec(`DELETE FROM paper_positions WHERE account_id = ? AND symbol = ?`, p.AccountID, p.Symbol)
		return err
	}
	now := p.UpdatedAt.Unix()
	if p.UpdatedAt.IsZero() {
		now = time.Now().Unix()
	}
	_, err := d.sql.Exec(`
		INSERT INTO paper_positions(account_id, symbol, name, market, shares, avg_cost, high_water_mark, last_buy_date, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, symbol) DO UPDATE SET
			name = excluded.name,
			market = excluded.market,
			shares = excluded.shares,
			avg_cost = excluded.avg_cost,
			high_water_mark = excluded.high_water_mark,
			last_buy_date = excluded.last_buy_date,
			updated_at = excluded.updated_at
	`, p.AccountID, p.Symbol, p.Name, p.Market, p.Shares, p.AvgCost, p.HighWaterMark, p.LastBuyDate, now)
	return err
}

// UpdatePositionHighWaterMark raises the tracked peak price for trailing stop monitoring.
func (d *DB) UpdatePositionHighWaterMark(accountID int64, symbol string, price float64) error {
	_, err := d.sql.Exec(`
		UPDATE paper_positions
		SET high_water_mark = CASE WHEN ? > high_water_mark THEN ? ELSE high_water_mark END,
		    updated_at = ?
		WHERE account_id = ? AND symbol = ?
	`, price, price, time.Now().Unix(), accountID, symbol)
	return err
}

// InsertPaperTrade appends a trade record.
func (d *DB) InsertPaperTrade(t PaperTrade) (int64, error) {
	ts := t.TradedAt.Unix()
	if t.TradedAt.IsZero() {
		ts = time.Now().Unix()
	}
	res, err := d.sql.Exec(`
		INSERT INTO paper_trades(
			account_id, symbol, name, market, side, price, shares, amount,
			commission, stamp_duty, realized_pnl, hold_days, strategy, reason, plan_id, traded_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, t.AccountID, t.Symbol, t.Name, t.Market, t.Side, t.Price, t.Shares, t.Amount,
		t.Commission, t.StampDuty, t.RealizedPnL, t.HoldDays, t.Strategy, t.Reason, t.PlanID, ts)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListPaperTrades returns recent trades for an account ordered newest first.
func (d *DB) ListPaperTrades(accountID int64, limit int) ([]PaperTrade, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := d.sql.Query(`
		SELECT id, account_id, symbol, name, market, side, price, shares, amount,
		       commission, stamp_duty, realized_pnl, hold_days, strategy, reason, plan_id, traded_at
		FROM paper_trades
		WHERE account_id = ?
		ORDER BY traded_at DESC, id DESC
		LIMIT ?
	`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PaperTrade
	for rows.Next() {
		var t PaperTrade
		var tradedAt int64
		if err := rows.Scan(
			&t.ID, &t.AccountID, &t.Symbol, &t.Name, &t.Market, &t.Side, &t.Price, &t.Shares, &t.Amount,
			&t.Commission, &t.StampDuty, &t.RealizedPnL, &t.HoldDays, &t.Strategy, &t.Reason, &t.PlanID, &tradedAt,
		); err != nil {
			return nil, err
		}
		t.TradedAt = time.Unix(tradedAt, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpsertPaperNAVSnapshot stores or updates the daily NAV snapshot.
func (d *DB) UpsertPaperNAVSnapshot(s PaperNAVSnapshot) error {
	_, err := d.sql.Exec(`
		INSERT INTO paper_nav_snapshots(account_id, nav_date, equity, cash, market_value, daily_pnl, drawdown_pct)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, nav_date) DO UPDATE SET
			equity = excluded.equity,
			cash = excluded.cash,
			market_value = excluded.market_value,
			daily_pnl = excluded.daily_pnl,
			drawdown_pct = excluded.drawdown_pct
	`, s.AccountID, s.NavDate, s.Equity, s.Cash, s.MarketValue, s.DailyPnL, s.DrawdownPct)
	return err
}

// ListPaperNAVSnapshots returns NAV history ordered chronologically.
func (d *DB) ListPaperNAVSnapshots(accountID int64, limit int) ([]PaperNAVSnapshot, error) {
	if limit <= 0 {
		limit = 365
	}
	rows, err := d.sql.Query(`
		SELECT account_id, nav_date, equity, cash, market_value, daily_pnl, drawdown_pct
		FROM paper_nav_snapshots
		WHERE account_id = ?
		ORDER BY nav_date ASC
		LIMIT ?
	`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PaperNAVSnapshot
	for rows.Next() {
		var s PaperNAVSnapshot
		if err := rows.Scan(&s.AccountID, &s.NavDate, &s.Equity, &s.Cash, &s.MarketValue, &s.DailyPnL, &s.DrawdownPct); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
