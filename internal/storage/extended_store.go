package storage

import "time"

// PromptTemplate stores a reusable DeepSeek prompt template.
type PromptTemplate struct {
	ID        int64
	Name      string
	Category  string
	Content   string
	CreatedAt time.Time
}

// Recommendation stores an AI stock recommendation for forward return backtesting.
type Recommendation struct {
	ID            int64
	Symbol        string
	Name          string
	Rating        string // "强烈关注" | "逢低关注" | "中性观望" | "规避"
	EntryPrice    float64
	TargetPrice   float64
	StopLoss      float64
	Reason        string
	Model         string
	RecommendDate string // YYYY-MM-DD
	Return5D      float64
	Return10D     float64
	Return20D     float64
	BenchReturn5D float64
	Backtested    bool
	CreatedAt     time.Time
}

// KnowledgeDoc stores a local private knowledge base document or long-term memory note.
type KnowledgeDoc struct {
	ID        int64
	Title     string
	Category  string // "memory" | "research" | "strategy"
	Tags      string
	Content   string
	UpdatedAt time.Time
}

// MCPServer stores an external MCP server configuration.
type MCPServer struct {
	ID        int64
	Name      string
	Transport string // "stdio" | "http"
	Endpoint  string // command or URL
	Enabled   bool
	CreatedAt time.Time
}

// CronTask stores a scheduled background automation task.
type CronTask struct {
	ID        int64
	Name      string
	Kind      string // "morning_strategy" | "daily_review" | "signal_scan" | "recommend_backtest"
	Schedule  string // "HH:MM" (weekdays)
	PushBot   bool   // push result to Feishu/DingTalk
	Enabled   bool
	LastRunAt *time.Time
	LastMsg   string
	CreatedAt time.Time
}

// TradePlan stores a daily operation plan or trade journal entry.
type TradePlan struct {
	ID           int64
	PlanDate     string // YYYY-MM-DD
	Symbol       string
	Name         string
	Direction    string // "买入" | "卖出" | "观望" | "复盘笔记"
	TriggerPrice float64
	TargetPrice  float64
	StopLoss     float64
	Note         string
	Status       string // "待执行" | "已执行" | "已取消"
	CreatedAt    time.Time
}

// FundItem stores a followed OTC mutual fund.
type FundItem struct {
	Code    string
	Name    string
	AddedAt time.Time
}

func (d *DB) migrateExtended() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS watchlist_groups (
			name TEXT PRIMARY KEY,
			sort_order INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS prompt_templates (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			category TEXT NOT NULL DEFAULT '通用',
			content TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS ai_recommendations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL,
			rating TEXT NOT NULL DEFAULT '关注',
			entry_price REAL NOT NULL DEFAULT 0,
			target_price REAL NOT NULL DEFAULT 0,
			stop_loss REAL NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			recommend_date TEXT NOT NULL,
			return_5d REAL NOT NULL DEFAULT 0,
			return_10d REAL NOT NULL DEFAULT 0,
			return_20d REAL NOT NULL DEFAULT 0,
			bench_return_5d REAL NOT NULL DEFAULT 0,
			backtested INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS knowledge_docs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			category TEXT NOT NULL DEFAULT 'research',
			tags TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS mcp_servers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			transport TEXT NOT NULL DEFAULT 'http',
			endpoint TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cron_tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			schedule TEXT NOT NULL,
			push_bot INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_run_at INTEGER NOT NULL DEFAULT 0,
			last_msg TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS trade_plans (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			plan_date TEXT NOT NULL,
			symbol TEXT NOT NULL,
			name TEXT NOT NULL,
			direction TEXT NOT NULL DEFAULT '买入',
			trigger_price REAL NOT NULL DEFAULT 0,
			target_price REAL NOT NULL DEFAULT 0,
			stop_loss REAL NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '待执行',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS fund_watchlist (
			code TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			added_at INTEGER NOT NULL
		);`,
	}
	for _, s := range stmts {
		if _, err := d.sql.Exec(s); err != nil {
			return err
		}
	}
	return d.seedExtendedDefaults()
}

func (d *DB) seedExtendedDefaults() error {
	now := time.Now().Unix()

	// Seed default watchlist groups
	for i, g := range []string{"默认自选", "核心持仓", "观察池"} {
		_, _ = d.sql.Exec(`INSERT OR IGNORE INTO watchlist_groups(name, sort_order) VALUES (?, ?)`, g, i)
	}

	// Seed built-in prompt templates if empty
	var tplCount int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM prompt_templates`).Scan(&tplCount); err == nil && tplCount == 0 {
		defaults := []PromptTemplate{
			{Name: "多维技术诊股", Category: "个股", Content: "请调用工具获取标的实时行情、日K线技术指标（MA/BOLL/MACD/KDJ/RSI/神奇九转/背离）及大盘指数，给出趋势结构、量价评估、关键支撑阻力位与风控建议。"},
			{Name: "板块资金轮动扫描", Category: "大盘", Content: "请获取今日大盘指数、行业与概念板块主力资金净流入 Top 5 与财联社快讯，分析当前市场主线资金流向与短线轮动机会。"},
			{Name: "自选股持仓体检", Category: "持仓", Content: "请调用 get_watchlist 获取我的自选股与最新涨跌幅，按强弱分级并指出需要警惕跌破支撑或关注突破机会的标的。"},
			{Name: "游资与筹码分析", Category: "筹码", Content: "请查询该标的的股东户数变化、筹码集中度及近期量价走势，评估主力吸筹/派发状态与潜在风险。"},
		}
		for _, t := range defaults {
			_, _ = d.sql.Exec(`INSERT INTO prompt_templates(name, category, content, created_at) VALUES (?, ?, ?, ?)`, t.Name, t.Category, t.Content, now)
		}
	}

	// Seed default cron tasks if empty
	var cronCount int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM cron_tasks`).Scan(&cronCount); err == nil && cronCount == 0 {
		crons := []CronTask{
			{Name: "盘前必读自动生成", Kind: "morning_strategy", Schedule: "08:45", PushBot: true, Enabled: false},
			{Name: "盘后每日交易复盘", Kind: "daily_review", Schedule: "16:10", PushBot: true, Enabled: true},
			{Name: "每周五交易归纳复盘", Kind: "weekly_review", Schedule: "16:15", PushBot: true, Enabled: true},
			{Name: "月末交易深度复盘", Kind: "monthly_review", Schedule: "16:20", PushBot: true, Enabled: true},
			{Name: "AI 推荐自动回测", Kind: "recommend_backtest", Schedule: "18:30", PushBot: false, Enabled: false},
		}
		for _, c := range crons {
			p, e := 0, 0
			if c.PushBot {
				p = 1
			}
			if c.Enabled {
				e = 1
			}
			_, _ = d.sql.Exec(`INSERT INTO cron_tasks(name, kind, schedule, push_bot, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?)`, c.Name, c.Kind, c.Schedule, p, e, now)
		}
	}

	// Seed starter OTC funds if empty
	var fundCount int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM fund_watchlist`).Scan(&fundCount); err == nil && fundCount == 0 {
		funds := []FundItem{
			{Code: "110011", Name: "易方达中小盘混合"},
			{Code: "161725", Name: "招商中证白酒指数(LOF)A"},
			{Code: "005827", Name: "易方达蓝筹精选混合"},
		}
		for _, f := range funds {
			_, _ = d.sql.Exec(`INSERT OR IGNORE INTO fund_watchlist(code, name, added_at) VALUES (?, ?, ?)`, f.Code, f.Name, now)
		}
	}
	return nil
}

// --- Watchlist Groups & Position ---

func (d *DB) ListWatchGroups() ([]string, error) {
	rows, err := d.sql.Query(`SELECT name FROM watchlist_groups ORDER BY sort_order ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddWatchGroup(name string) error {
	_, err := d.sql.Exec(`INSERT OR IGNORE INTO watchlist_groups(name, sort_order) VALUES (?, 99)`, name)
	return err
}

func (d *DB) UpdateWatchPosition(symbol, groupName string, costPrice, shares float64) error {
	if groupName == "" {
		groupName = "默认自选"
	}
	_, err := d.sql.Exec(`UPDATE watchlist_items SET group_name = ?, cost_price = ?, shares = ? WHERE symbol = ?`, groupName, costPrice, shares, symbol)
	return err
}

// --- Prompt Templates ---

func (d *DB) ListPromptTemplates() ([]PromptTemplate, error) {
	rows, err := d.sql.Query(`SELECT id, name, category, content, created_at FROM prompt_templates ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PromptTemplate
	for rows.Next() {
		var t PromptTemplate
		var ts int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Category, &t.Content, &ts); err == nil {
			t.CreatedAt = time.Unix(ts, 0)
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddPromptTemplate(t PromptTemplate) (int64, error) {
	res, err := d.sql.Exec(`INSERT INTO prompt_templates(name, category, content, created_at) VALUES (?, ?, ?, ?)`, t.Name, t.Category, t.Content, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) DeletePromptTemplate(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM prompt_templates WHERE id = ?`, id)
	return err
}

// --- AI Recommendations & Backtest ---

func (d *DB) AddRecommendation(r Recommendation) (int64, error) {
	if r.RecommendDate == "" {
		r.RecommendDate = time.Now().Format("2006-01-02")
	}
	res, err := d.sql.Exec(`
		INSERT INTO ai_recommendations(symbol, name, rating, entry_price, target_price, stop_loss, reason, model, recommend_date, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.Symbol, r.Name, r.Rating, r.EntryPrice, r.TargetPrice, r.StopLoss, r.Reason, r.Model, r.RecommendDate, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) ListRecommendations(limit int) ([]Recommendation, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(`
		SELECT id, symbol, name, rating, entry_price, target_price, stop_loss, reason, model, recommend_date,
		       return_5d, return_10d, return_20d, bench_return_5d, backtested, created_at
		FROM ai_recommendations ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recommendation
	for rows.Next() {
		var r Recommendation
		var bt int
		var ts int64
		if err := rows.Scan(&r.ID, &r.Symbol, &r.Name, &r.Rating, &r.EntryPrice, &r.TargetPrice, &r.StopLoss,
			&r.Reason, &r.Model, &r.RecommendDate, &r.Return5D, &r.Return10D, &r.Return20D, &r.BenchReturn5D, &bt, &ts); err == nil {
			r.Backtested = bt != 0
			r.CreatedAt = time.Unix(ts, 0)
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (d *DB) UpdateRecommendationBacktest(id int64, r5, r10, r20, bench5 float64) error {
	_, err := d.sql.Exec(`
		UPDATE ai_recommendations
		SET return_5d = ?, return_10d = ?, return_20d = ?, bench_return_5d = ?, backtested = 1
		WHERE id = ?
	`, r5, r10, r20, bench5, id)
	return err
}

func (d *DB) DeleteRecommendation(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM ai_recommendations WHERE id = ?`, id)
	return err
}

// --- Knowledge Base & Long-Term Memory ---

func (d *DB) AddKnowledgeDoc(doc KnowledgeDoc) (int64, error) {
	res, err := d.sql.Exec(`INSERT INTO knowledge_docs(title, category, tags, content, updated_at) VALUES (?, ?, ?, ?, ?)`,
		doc.Title, doc.Category, doc.Tags, doc.Content, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) ListKnowledgeDocs(query string, limit int) ([]KnowledgeDoc, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows interface {
		Next() bool
		Scan(...any) error
		Close() error
		Err() error
	}
	var err error
	if query != "" {
		like := "%" + query + "%"
		rows, err = d.sql.Query(`
			SELECT id, title, category, tags, content, updated_at
			FROM knowledge_docs
			WHERE title LIKE ? OR tags LIKE ? OR content LIKE ?
			ORDER BY updated_at DESC LIMIT ?
		`, like, like, like, limit)
	} else {
		rows, err = d.sql.Query(`SELECT id, title, category, tags, content, updated_at FROM knowledge_docs ORDER BY updated_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KnowledgeDoc
	for rows.Next() {
		var doc KnowledgeDoc
		var ts int64
		if err := rows.Scan(&doc.ID, &doc.Title, &doc.Category, &doc.Tags, &doc.Content, &ts); err == nil {
			doc.UpdatedAt = time.Unix(ts, 0)
			out = append(out, doc)
		}
	}
	return out, rows.Err()
}

func (d *DB) DeleteKnowledgeDoc(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM knowledge_docs WHERE id = ?`, id)
	return err
}

// --- MCP Servers ---

func (d *DB) ListMCPServers() ([]MCPServer, error) {
	rows, err := d.sql.Query(`SELECT id, name, transport, endpoint, enabled, created_at FROM mcp_servers ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPServer
	for rows.Next() {
		var m MCPServer
		var en int
		var ts int64
		if err := rows.Scan(&m.ID, &m.Name, &m.Transport, &m.Endpoint, &en, &ts); err == nil {
			m.Enabled = en != 0
			m.CreatedAt = time.Unix(ts, 0)
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddMCPServer(m MCPServer) (int64, error) {
	en := 0
	if m.Enabled {
		en = 1
	}
	res, err := d.sql.Exec(`INSERT INTO mcp_servers(name, transport, endpoint, enabled, created_at) VALUES (?, ?, ?, ?, ?)`,
		m.Name, m.Transport, m.Endpoint, en, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) SetMCPServerEnabled(id int64, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := d.sql.Exec(`UPDATE mcp_servers SET enabled = ? WHERE id = ?`, v, id)
	return err
}

func (d *DB) DeleteMCPServer(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM mcp_servers WHERE id = ?`, id)
	return err
}

// --- Cron Tasks ---

func (d *DB) ListCronTasks() ([]CronTask, error) {
	rows, err := d.sql.Query(`SELECT id, name, kind, schedule, push_bot, enabled, last_run_at, last_msg, created_at FROM cron_tasks ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CronTask
	for rows.Next() {
		var c CronTask
		var pb, en int
		var lastRun, ts int64
		if err := rows.Scan(&c.ID, &c.Name, &c.Kind, &c.Schedule, &pb, &en, &lastRun, &c.LastMsg, &ts); err == nil {
			c.PushBot = pb != 0
			c.Enabled = en != 0
			if lastRun > 0 {
				t := time.Unix(lastRun, 0)
				c.LastRunAt = &t
			}
			c.CreatedAt = time.Unix(ts, 0)
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddCronTask(c CronTask) (int64, error) {
	pb, en := 0, 0
	if c.PushBot {
		pb = 1
	}
	if c.Enabled {
		en = 1
	}
	res, err := d.sql.Exec(`INSERT INTO cron_tasks(name, kind, schedule, push_bot, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.Name, c.Kind, c.Schedule, pb, en, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) SetCronTaskEnabled(id int64, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := d.sql.Exec(`UPDATE cron_tasks SET enabled = ? WHERE id = ?`, v, id)
	return err
}

func (d *DB) MarkCronTaskRun(id int64, at time.Time, msg string) error {
	_, err := d.sql.Exec(`UPDATE cron_tasks SET last_run_at = ?, last_msg = ? WHERE id = ?`, at.Unix(), msg, id)
	return err
}

func (d *DB) DeleteCronTask(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM cron_tasks WHERE id = ?`, id)
	return err
}

// --- Trade Plans & Journal ---

func (d *DB) ListTradePlans(limit int) ([]TradePlan, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(`
		SELECT id, plan_date, symbol, name, direction, trigger_price, target_price, stop_loss, note, status, created_at
		FROM trade_plans ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TradePlan
	for rows.Next() {
		var p TradePlan
		var ts int64
		if err := rows.Scan(&p.ID, &p.PlanDate, &p.Symbol, &p.Name, &p.Direction, &p.TriggerPrice, &p.TargetPrice, &p.StopLoss, &p.Note, &p.Status, &ts); err == nil {
			p.CreatedAt = time.Unix(ts, 0)
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddTradePlan(p TradePlan) (int64, error) {
	if p.PlanDate == "" {
		p.PlanDate = time.Now().Format("2006-01-02")
	}
	if p.Status == "" {
		p.Status = "待执行"
	}
	res, err := d.sql.Exec(`
		INSERT INTO trade_plans(plan_date, symbol, name, direction, trigger_price, target_price, stop_loss, note, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.PlanDate, p.Symbol, p.Name, p.Direction, p.TriggerPrice, p.TargetPrice, p.StopLoss, p.Note, p.Status, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) UpdateTradePlanStatus(id int64, status string) error {
	_, err := d.sql.Exec(`UPDATE trade_plans SET status = ? WHERE id = ?`, status, id)
	return err
}

func (d *DB) DeleteTradePlan(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM trade_plans WHERE id = ?`, id)
	return err
}

// --- OTC Mutual Funds ---

func (d *DB) ListFundWatchlist() ([]FundItem, error) {
	rows, err := d.sql.Query(`SELECT code, name, added_at FROM fund_watchlist ORDER BY added_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FundItem
	for rows.Next() {
		var f FundItem
		var ts int64
		if err := rows.Scan(&f.Code, &f.Name, &ts); err == nil {
			f.AddedAt = time.Unix(ts, 0)
			out = append(out, f)
		}
	}
	return out, rows.Err()
}

func (d *DB) AddFundWatch(code, name string) error {
	_, err := d.sql.Exec(`INSERT OR REPLACE INTO fund_watchlist(code, name, added_at) VALUES (?, ?, ?)`, code, name, time.Now().Unix())
	return err
}

func (d *DB) DeleteFundWatch(code string) error {
	_, err := d.sql.Exec(`DELETE FROM fund_watchlist WHERE code = ?`, code)
	return err
}
