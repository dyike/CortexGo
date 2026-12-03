package storage

import "time"

// ListAlertRules returns all configured alert rules ordered by creation time descending.
func (d *DB) ListAlertRules() ([]AlertRule, error) {
	rows, err := d.sql.Query(`
		SELECT id, symbol, name, kind, threshold, enabled, last_fired, created_at
		FROM alert_rules
		ORDER BY id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertRule
	for rows.Next() {
		var r AlertRule
		var enabled int
		var lastFired, createdAt int64
		if err := rows.Scan(&r.ID, &r.Symbol, &r.Name, &r.Kind, &r.Threshold, &enabled, &lastFired, &createdAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		if lastFired > 0 {
			t := time.Unix(lastFired, 0)
			r.LastFired = &t
		}
		r.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddAlertRule inserts a new alert rule.
func (d *DB) AddAlertRule(r AlertRule) (int64, error) {
	now := time.Now().Unix()
	enabled := 0
	if r.Enabled {
		enabled = 1
	}
	res, err := d.sql.Exec(`
		INSERT INTO alert_rules(symbol, name, kind, threshold, enabled, last_fired, created_at)
		VALUES (?, ?, ?, ?, ?, 0, ?)
	`, r.Symbol, r.Name, r.Kind, r.Threshold, enabled, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// SetAlertRuleEnabled toggles an alert rule.
func (d *DB) SetAlertRuleEnabled(id int64, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := d.sql.Exec(`UPDATE alert_rules SET enabled = ? WHERE id = ?`, v, id)
	return err
}

// MarkAlertRuleFired records the last trigger timestamp for cooldown deduplication.
func (d *DB) MarkAlertRuleFired(id int64, at time.Time) error {
	_, err := d.sql.Exec(`UPDATE alert_rules SET last_fired = ? WHERE id = ?`, at.Unix(), id)
	return err
}

// DeleteAlertRule removes an alert rule.
func (d *DB) DeleteAlertRule(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM alert_rules WHERE id = ?`, id)
	return err
}

// AppendSignalLog records a triggered alert or technical signal.
func (d *DB) AppendSignalLog(log SignalLog) (int64, error) {
	created := log.CreatedAt.Unix()
	if log.CreatedAt.IsZero() {
		created = time.Now().Unix()
	}
	res, err := d.sql.Exec(`
		INSERT INTO signal_logs(symbol, name, direction, title, detail, price, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, log.Symbol, log.Name, log.Direction, log.Title, log.Detail, log.Price, created)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListSignalLogs returns the latest signal/alert events.
func (d *DB) ListSignalLogs(limit int) ([]SignalLog, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(`
		SELECT id, symbol, name, direction, title, detail, price, created_at
		FROM signal_logs
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SignalLog
	for rows.Next() {
		var l SignalLog
		var createdAt int64
		if err := rows.Scan(&l.ID, &l.Symbol, &l.Name, &l.Direction, &l.Title, &l.Detail, &l.Price, &createdAt); err != nil {
			return nil, err
		}
		l.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, l)
	}
	return out, rows.Err()
}

// SaveReviewReport inserts a generated morning strategy or daily review report.
func (d *DB) SaveReviewReport(r ReviewReport) (int64, error) {
	created := r.CreatedAt.Unix()
	if r.CreatedAt.IsZero() {
		created = time.Now().Unix()
	}
	res, err := d.sql.Exec(`
		INSERT INTO review_reports(report_date, kind, title, content, model, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, r.ReportDate, r.Kind, r.Title, r.Content, r.Model, created)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListReviewReports returns archived morning/daily review reports.
func (d *DB) ListReviewReports(limit int) ([]ReviewReport, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := d.sql.Query(`
		SELECT id, report_date, kind, title, content, model, created_at
		FROM review_reports
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ReviewReport
	for rows.Next() {
		var r ReviewReport
		var createdAt int64
		if err := rows.Scan(&r.ID, &r.ReportDate, &r.Kind, &r.Title, &r.Content, &r.Model, &createdAt); err != nil {
			return nil, err
		}
		r.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteReviewReport removes a saved review report.
func (d *DB) DeleteReviewReport(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM review_reports WHERE id = ?`, id)
	return err
}
