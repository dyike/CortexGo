package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const (
	DefaultLiveAccountName   = "us_ai_live_100"
	BrokerLiveAccountName    = "us_ai_longbridge"
	DefaultHKLiveAccountName = "hk_ai_live_local"
	BrokerHKLiveAccountName  = "hk_ai_longbridge"
)

// LiveAccount stores the persistent $100 US AI paper trading account.
// Monetary values are persisted as exact decimal strings to avoid float drift.
type LiveAccount struct {
	ID                 int64
	Name               string
	Currency           string
	InitialCash        string
	Cash               string
	BenchmarkSymbol    string
	BenchmarkBasePrice string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// LivePosition holds a fractional-share position in a LiveAccount.
type LivePosition struct {
	AccountID int64
	Symbol    string
	Shares    string
	AvgCost   string
	UpdatedAt time.Time
}

// LiveDecision records a single AI decision cycle with full audit payload
// (input market snapshot JSON + raw model structured JSON output).
type LiveDecision struct {
	ID            int64
	AccountID     int64
	BarTime       string
	Model         string
	Action        string // "BUY" | "SELL" | "HOLD"
	Symbol        string
	NotionalUSD   string
	Confidence    float64
	Reason        string
	Monologue     string
	Status        string // "filled" | "hold" | "rejected" | "error"
	RejectReason  string
	SnapshotJSON  string
	RawOutputJSON string
	InputTokens   int
	OutputTokens  int
	CreatedAt     time.Time
}

// LiveTrade records an atomically filled simulated trade linked to a LiveDecision.
type LiveTrade struct {
	ID          int64
	AccountID   int64
	DecisionID  int64
	Symbol      string
	Side        string // "BUY" | "SELL"
	FillPrice   string
	QuotePrice  string
	BidPrice    string
	AskPrice    string
	Shares      string
	NotionalUSD string
	FeeUSD      string
	SlippageBps float64
	RealizedPnL string
	CashAfter   string
	QuoteTime   time.Time
	ExecutedAt  time.Time
}

// LiveEquityPoint stores a timestamped equity & QQQ benchmark point for the live curve.
type LiveEquityPoint struct {
	ID             int64
	AccountID      int64
	Timestamp      time.Time
	Label          string
	EquityUSD      string
	CashUSD        string
	MarketValueUSD string
	StrategyNAV    float64
	BenchmarkPrice float64
	BenchmarkNAV   float64
}

// LiveFillTxInput encapsulates all mutations that must commit atomically for a simulated fill.
type LiveFillTxInput struct {
	AccountID      int64
	DecisionID     int64
	NewCash        string
	PositionSymbol string
	NewShares      string // "0" deletes the position row
	NewAvgCost     string
	DeletePosition bool
	Trade          LiveTrade
}

func (d *DB) migrateLiveTrade() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS live_accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			currency TEXT NOT NULL DEFAULT 'USD',
			initial_cash TEXT NOT NULL DEFAULT '100.000000',
			cash TEXT NOT NULL DEFAULT '100.000000',
			benchmark_symbol TEXT NOT NULL DEFAULT 'usQQQ',
			benchmark_base_price TEXT NOT NULL DEFAULT '0',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS live_positions (
			account_id INTEGER NOT NULL,
			symbol TEXT NOT NULL,
			shares TEXT NOT NULL DEFAULT '0',
			avg_cost TEXT NOT NULL DEFAULT '0',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (account_id, symbol),
			FOREIGN KEY(account_id) REFERENCES live_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS live_decisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			bar_time TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT 'HOLD',
			symbol TEXT NOT NULL DEFAULT '',
			notional_usd TEXT NOT NULL DEFAULT '0',
			confidence REAL NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			monologue TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'hold',
			reject_reason TEXT NOT NULL DEFAULT '',
			snapshot_json TEXT NOT NULL DEFAULT '{}',
			raw_output_json TEXT NOT NULL DEFAULT '{}',
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			FOREIGN KEY(account_id) REFERENCES live_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_live_decisions_acc_time ON live_decisions(account_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS live_trades (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			decision_id INTEGER NOT NULL,
			symbol TEXT NOT NULL,
			side TEXT NOT NULL,
			fill_price TEXT NOT NULL,
			quote_price TEXT NOT NULL,
			bid_price TEXT NOT NULL DEFAULT '0',
			ask_price TEXT NOT NULL DEFAULT '0',
			shares TEXT NOT NULL,
			notional_usd TEXT NOT NULL,
			fee_usd TEXT NOT NULL DEFAULT '0',
			slippage_bps REAL NOT NULL DEFAULT 0,
			realized_pnl TEXT NOT NULL DEFAULT '0',
			cash_after TEXT NOT NULL,
			quote_time INTEGER NOT NULL,
			executed_at INTEGER NOT NULL,
			FOREIGN KEY(account_id) REFERENCES live_accounts(id) ON DELETE CASCADE,
			FOREIGN KEY(decision_id) REFERENCES live_decisions(id) ON DELETE RESTRICT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_live_trades_acc_time ON live_trades(account_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS live_equity_points (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			ts INTEGER NOT NULL,
			label TEXT NOT NULL,
			equity_usd TEXT NOT NULL,
			cash_usd TEXT NOT NULL,
			market_value_usd TEXT NOT NULL,
			strategy_nav REAL NOT NULL DEFAULT 1,
			benchmark_price REAL NOT NULL DEFAULT 0,
			benchmark_nav REAL NOT NULL DEFAULT 1,
			FOREIGN KEY(account_id) REFERENCES live_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_live_equity_acc_ts ON live_equity_points(account_id, ts ASC);`,
		`UPDATE live_accounts SET currency = 'HKD' WHERE name LIKE 'hk_%' AND currency = 'USD';`,
	}
	for _, s := range stmts {
		if _, err := d.sql.Exec(s); err != nil {
			return fmt.Errorf("migrate live_trade sqlite: %w", err)
		}
	}
	return nil
}

// GetOrCreateLiveAccount loads the persistent live account or initializes one with initialCash.
func (d *DB) GetOrCreateLiveAccount(name, initialCash, benchmarkSymbol string) (LiveAccount, error) {
	if name == "" {
		name = DefaultLiveAccountName
	}
	if initialCash == "" {
		initialCash = "100.000000"
	}
	if benchmarkSymbol == "" {
		benchmarkSymbol = "usQQQ"
	}
	acc, err := d.GetLiveAccountByName(name)
	if err == nil {
		return acc, nil
	}
	if err != sql.ErrNoRows {
		return LiveAccount{}, err
	}
	currency := "USD"
	if strings.HasPrefix(strings.ToLower(name), "hk_") {
		currency = "HKD"
	}
	now := time.Now().Unix()
	res, err := d.sql.Exec(`
		INSERT INTO live_accounts(name, currency, initial_cash, cash, benchmark_symbol, benchmark_base_price, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, '0', ?, ?)
	`, name, currency, initialCash, initialCash, benchmarkSymbol, now, now)
	if err != nil {
		return LiveAccount{}, err
	}
	id, _ := res.LastInsertId()
	return LiveAccount{
		ID:                 id,
		Name:               name,
		Currency:           currency,
		InitialCash:        initialCash,
		Cash:               initialCash,
		BenchmarkSymbol:    benchmarkSymbol,
		BenchmarkBasePrice: "0",
		CreatedAt:          time.Unix(now, 0),
		UpdatedAt:          time.Unix(now, 0),
	}, nil
}

// GetLiveAccountByName fetches a live account by unique name.
func (d *DB) GetLiveAccountByName(name string) (LiveAccount, error) {
	var acc LiveAccount
	var cAt, uAt int64
	err := d.sql.QueryRow(`
		SELECT id, name, currency, initial_cash, cash, benchmark_symbol, benchmark_base_price, created_at, updated_at
		FROM live_accounts WHERE name = ?
	`, name).Scan(
		&acc.ID, &acc.Name, &acc.Currency, &acc.InitialCash, &acc.Cash,
		&acc.BenchmarkSymbol, &acc.BenchmarkBasePrice, &cAt, &uAt,
	)
	if err != nil {
		return LiveAccount{}, err
	}
	acc.CreatedAt = time.Unix(cAt, 0)
	acc.UpdatedAt = time.Unix(uAt, 0)
	return acc, nil
}

// UpdateLiveBenchmarkBase sets the initial QQQ benchmark price once observed.
func (d *DB) UpdateLiveBenchmarkBase(accountID int64, basePrice string) error {
	_, err := d.sql.Exec(`
		UPDATE live_accounts SET benchmark_base_price = ?, updated_at = ? WHERE id = ?
	`, basePrice, time.Now().Unix(), accountID)
	return err
}

// UpdateLiveAccountBudget adjusts a live account's initial budget and available cash
// without clearing open positions, trades, or decision history.
func (d *DB) UpdateLiveAccountBudget(accountID int64, initialCash, cash string) error {
	_, err := d.sql.Exec(`
		UPDATE live_accounts SET initial_cash = ?, cash = ?, updated_at = ? WHERE id = ?
	`, initialCash, cash, time.Now().Unix(), accountID)
	return err
}

// ResetLiveAccount clears positions, trades, decisions, and equity points and resets cash.
func (d *DB) ResetLiveAccount(accountID int64, initialCash, benchmarkSymbol string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	if _, err := tx.Exec(`DELETE FROM live_trades WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM live_decisions WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM live_positions WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM live_equity_points WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE live_accounts
		SET initial_cash = ?, cash = ?, benchmark_symbol = ?, benchmark_base_price = '0', updated_at = ?
		WHERE id = ?
	`, initialCash, initialCash, benchmarkSymbol, now, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListLivePositions returns all open positions for an account.
func (d *DB) ListLivePositions(accountID int64) ([]LivePosition, error) {
	rows, err := d.sql.Query(`
		SELECT account_id, symbol, shares, avg_cost, updated_at
		FROM live_positions
		WHERE account_id = ?
		ORDER BY symbol ASC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LivePosition
	for rows.Next() {
		var p LivePosition
		var uAt int64
		if err := rows.Scan(&p.AccountID, &p.Symbol, &p.Shares, &p.AvgCost, &uAt); err != nil {
			return nil, err
		}
		p.UpdatedAt = time.Unix(uAt, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetLivePosition fetches a single open position.
func (d *DB) GetLivePosition(accountID int64, symbol string) (LivePosition, bool, error) {
	var p LivePosition
	var uAt int64
	err := d.sql.QueryRow(`
		SELECT account_id, symbol, shares, avg_cost, updated_at
		FROM live_positions
		WHERE account_id = ? AND symbol = ?
	`, accountID, symbol).Scan(&p.AccountID, &p.Symbol, &p.Shares, &p.AvgCost, &uAt)
	if err == sql.ErrNoRows {
		return LivePosition{}, false, nil
	}
	if err != nil {
		return LivePosition{}, false, err
	}
	p.UpdatedAt = time.Unix(uAt, 0)
	return p, true, nil
}

// InsertLiveDecision stores an AI decision audit row and returns its ID.
func (d *DB) InsertLiveDecision(dec LiveDecision) (int64, error) {
	created := dec.CreatedAt.Unix()
	if dec.CreatedAt.IsZero() {
		created = time.Now().Unix()
	}
	res, err := d.sql.Exec(`
		INSERT INTO live_decisions(
			account_id, bar_time, model, action, symbol, notional_usd, confidence,
			reason, monologue, status, reject_reason, snapshot_json, raw_output_json,
			input_tokens, output_tokens, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		dec.AccountID, dec.BarTime, dec.Model, dec.Action, dec.Symbol, dec.NotionalUSD, dec.Confidence,
		dec.Reason, dec.Monologue, dec.Status, dec.RejectReason, dec.SnapshotJSON, dec.RawOutputJSON,
		dec.InputTokens, dec.OutputTokens, created,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateLiveDecisionStatus updates the execution outcome of an existing decision row.
func (d *DB) UpdateLiveDecisionStatus(decisionID int64, status, rejectReason string) error {
	_, err := d.sql.Exec(`
		UPDATE live_decisions SET status = ?, reject_reason = ? WHERE id = ?
	`, status, rejectReason, decisionID)
	return err
}

// GetLiveDecision fetches a decision by ID for trade audit trail inspection.
func (d *DB) GetLiveDecision(id int64) (LiveDecision, error) {
	var dec LiveDecision
	var cAt int64
	err := d.sql.QueryRow(`
		SELECT id, account_id, bar_time, model, action, symbol, notional_usd, confidence,
		       reason, monologue, status, reject_reason, snapshot_json, raw_output_json,
		       input_tokens, output_tokens, created_at
		FROM live_decisions WHERE id = ?
	`, id).Scan(
		&dec.ID, &dec.AccountID, &dec.BarTime, &dec.Model, &dec.Action, &dec.Symbol,
		&dec.NotionalUSD, &dec.Confidence, &dec.Reason, &dec.Monologue, &dec.Status,
		&dec.RejectReason, &dec.SnapshotJSON, &dec.RawOutputJSON,
		&dec.InputTokens, &dec.OutputTokens, &cAt,
	)
	if err != nil {
		return LiveDecision{}, err
	}
	dec.CreatedAt = time.Unix(cAt, 0)
	return dec, nil
}

// ListLiveDecisions returns recent AI decisions newest-first.
func (d *DB) ListLiveDecisions(accountID int64, limit int) ([]LiveDecision, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(`
		SELECT id, account_id, bar_time, model, action, symbol, notional_usd, confidence,
		       reason, monologue, status, reject_reason, snapshot_json, raw_output_json,
		       input_tokens, output_tokens, created_at
		FROM live_decisions
		WHERE account_id = ?
		ORDER BY id DESC
		LIMIT ?
	`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LiveDecision
	for rows.Next() {
		var dec LiveDecision
		var cAt int64
		if err := rows.Scan(
			&dec.ID, &dec.AccountID, &dec.BarTime, &dec.Model, &dec.Action, &dec.Symbol,
			&dec.NotionalUSD, &dec.Confidence, &dec.Reason, &dec.Monologue, &dec.Status,
			&dec.RejectReason, &dec.SnapshotJSON, &dec.RawOutputJSON,
			&dec.InputTokens, &dec.OutputTokens, &cAt,
		); err != nil {
			return nil, err
		}
		dec.CreatedAt = time.Unix(cAt, 0)
		out = append(out, dec)
	}
	return out, rows.Err()
}

// ExecuteLiveFillTx atomically updates account cash, upserts/deletes the position,
// inserts the simulated trade, and marks the linked decision as filled.
func (d *DB) ExecuteLiveFillTx(in LiveFillTxInput) (LiveTrade, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return LiveTrade{}, err
	}
	defer tx.Rollback()

	now := in.Trade.ExecutedAt.Unix()
	if in.Trade.ExecutedAt.IsZero() {
		now = time.Now().Unix()
		in.Trade.ExecutedAt = time.Unix(now, 0)
	}
	quoteTs := in.Trade.QuoteTime.Unix()
	if in.Trade.QuoteTime.IsZero() {
		quoteTs = now
		in.Trade.QuoteTime = time.Unix(now, 0)
	}

	if _, err := tx.Exec(`
		UPDATE live_accounts SET cash = ?, updated_at = ? WHERE id = ?
	`, in.NewCash, now, in.AccountID); err != nil {
		return LiveTrade{}, fmt.Errorf("update cash: %w", err)
	}

	if in.DeletePosition {
		if _, err := tx.Exec(`
			DELETE FROM live_positions WHERE account_id = ? AND symbol = ?
		`, in.AccountID, in.PositionSymbol); err != nil {
			return LiveTrade{}, fmt.Errorf("delete position: %w", err)
		}
	} else {
		if _, err := tx.Exec(`
			INSERT INTO live_positions(account_id, symbol, shares, avg_cost, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(account_id, symbol) DO UPDATE SET
				shares = excluded.shares,
				avg_cost = excluded.avg_cost,
				updated_at = excluded.updated_at
		`, in.AccountID, in.PositionSymbol, in.NewShares, in.NewAvgCost, now); err != nil {
			return LiveTrade{}, fmt.Errorf("upsert position: %w", err)
		}
	}

	res, err := tx.Exec(`
		INSERT INTO live_trades(
			account_id, decision_id, symbol, side, fill_price, quote_price, bid_price, ask_price,
			shares, notional_usd, fee_usd, slippage_bps, realized_pnl, cash_after, quote_time, executed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		in.AccountID, in.DecisionID, in.Trade.Symbol, in.Trade.Side, in.Trade.FillPrice,
		in.Trade.QuotePrice, in.Trade.BidPrice, in.Trade.AskPrice, in.Trade.Shares,
		in.Trade.NotionalUSD, in.Trade.FeeUSD, in.Trade.SlippageBps, in.Trade.RealizedPnL,
		in.Trade.CashAfter, quoteTs, now,
	)
	if err != nil {
		return LiveTrade{}, fmt.Errorf("insert live trade: %w", err)
	}
	tradeID, _ := res.LastInsertId()

	if in.DecisionID > 0 {
		if _, err := tx.Exec(`
			UPDATE live_decisions SET status = 'filled', reject_reason = '' WHERE id = ?
		`, in.DecisionID); err != nil {
			return LiveTrade{}, fmt.Errorf("update decision status: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return LiveTrade{}, err
	}
	in.Trade.ID = tradeID
	return in.Trade, nil
}

// ListLiveTrades returns recent simulated trades newest-first.
func (d *DB) ListLiveTrades(accountID int64, limit int) ([]LiveTrade, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(`
		SELECT id, account_id, decision_id, symbol, side, fill_price, quote_price, bid_price, ask_price,
		       shares, notional_usd, fee_usd, slippage_bps, realized_pnl, cash_after, quote_time, executed_at
		FROM live_trades
		WHERE account_id = ?
		ORDER BY id DESC
		LIMIT ?
	`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LiveTrade
	for rows.Next() {
		var tr LiveTrade
		var qTs, eTs int64
		if err := rows.Scan(
			&tr.ID, &tr.AccountID, &tr.DecisionID, &tr.Symbol, &tr.Side, &tr.FillPrice,
			&tr.QuotePrice, &tr.BidPrice, &tr.AskPrice, &tr.Shares, &tr.NotionalUSD,
			&tr.FeeUSD, &tr.SlippageBps, &tr.RealizedPnL, &tr.CashAfter, &qTs, &eTs,
		); err != nil {
			return nil, err
		}
		tr.QuoteTime = time.Unix(qTs, 0)
		tr.ExecutedAt = time.Unix(eTs, 0)
		out = append(out, tr)
	}
	return out, rows.Err()
}

// AppendLiveEquityPoint inserts a new equity & QQQ benchmark point.
func (d *DB) AppendLiveEquityPoint(pt LiveEquityPoint) error {
	ts := pt.Timestamp.Unix()
	if pt.Timestamp.IsZero() {
		ts = time.Now().Unix()
	}
	_, err := d.sql.Exec(`
		INSERT INTO live_equity_points(
			account_id, ts, label, equity_usd, cash_usd, market_value_usd,
			strategy_nav, benchmark_price, benchmark_nav
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		pt.AccountID, ts, pt.Label, pt.EquityUSD, pt.CashUSD, pt.MarketValueUSD,
		pt.StrategyNAV, pt.BenchmarkPrice, pt.BenchmarkNAV,
	)
	return err
}

// ListLiveEquityPoints returns equity curve points chronologically (up to limit most recent).
func (d *DB) ListLiveEquityPoints(accountID int64, limit int) ([]LiveEquityPoint, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := d.sql.Query(`
		SELECT id, account_id, ts, label, equity_usd, cash_usd, market_value_usd,
		       strategy_nav, benchmark_price, benchmark_nav
		FROM (
			SELECT id, account_id, ts, label, equity_usd, cash_usd, market_value_usd,
			       strategy_nav, benchmark_price, benchmark_nav
			FROM live_equity_points
			WHERE account_id = ?
			ORDER BY ts DESC, id DESC
			LIMIT ?
		) sub
		ORDER BY ts ASC, id ASC
	`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LiveEquityPoint
	for rows.Next() {
		var pt LiveEquityPoint
		var ts int64
		if err := rows.Scan(
			&pt.ID, &pt.AccountID, &ts, &pt.Label, &pt.EquityUSD, &pt.CashUSD,
			&pt.MarketValueUSD, &pt.StrategyNAV, &pt.BenchmarkPrice, &pt.BenchmarkNAV,
		); err != nil {
			return nil, err
		}
		pt.Timestamp = time.Unix(ts, 0)
		out = append(out, pt)
	}
	return out, rows.Err()
}
