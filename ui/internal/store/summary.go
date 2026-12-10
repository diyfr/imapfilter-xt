package store

import (
	"context"
	"database/sql"
	"time"
)

// Facets liste les valeurs existantes de chaque critère, pour alimenter les listes de filtres.
type Facets struct {
	Accounts  []string `json:"accounts"`
	Mailboxes []string `json:"mailboxes"`
	Decisions []string `json:"decisions"`
	Sources   []string `json:"sources"`
	Rules     []string `json:"rules"`
	Statuses  []string `json:"statuses"`
	Folders   []string `json:"folders"`
	Levels    []string `json:"levels"`
	Events    []string `json:"events"`
}

func distinct(ctx context.Context, db *sql.DB, query string) ([]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) Facets(ctx context.Context) (*Facets, error) {
	db, info, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	col := func(c string) string {
		return "SELECT DISTINCT " + c + " FROM message_decisions WHERE " + c + " IS NOT NULL AND " + c +
			" <> '' ORDER BY " + c + " LIMIT 500"
	}
	f := &Facets{Levels: []string{}, Events: []string{}}
	targets := []struct {
		dst   *[]string
		query string
	}{
		{&f.Accounts, col("account_id")},
		{&f.Mailboxes, col("mailbox")},
		{&f.Decisions, col("decision")},
		{&f.Sources, col("decision_source")},
		{&f.Rules, col("rule_id")},
		{&f.Statuses, col("action_status")},
		{&f.Folders, col("action_folder")},
	}
	for _, t := range targets {
		if *t.dst, err = distinct(ctx, db, t.query); err != nil {
			return nil, err
		}
	}
	if info.tables["processing_logs"] {
		if f.Levels, err = distinct(ctx, db, "SELECT DISTINCT level FROM processing_logs ORDER BY level"); err != nil {
			return nil, err
		}
		if f.Events, err = distinct(ctx, db, "SELECT DISTINCT event FROM processing_logs ORDER BY event LIMIT 200"); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// Count est un compteur par valeur.
type Count struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}

// DayStat résume l'activité d'une journée (UTC).
type DayStat struct {
	Day     string `json:"day"`
	Total   int64  `json:"total"`
	Applied int64  `json:"applied"`
	Failed  int64  `json:"failed"`
}

// AccountState est l'état de santé d'un compte (pause après échecs).
type AccountState struct {
	Account     string `json:"account"`
	Failures    int64  `json:"failures"`
	NextRetryAt string `json:"next_retry_at"`
	LastSuccess string `json:"last_success_at"`
	LastError   string `json:"last_error"`
}

// LLMUsage cumule les appels au LLM par modèle.
type LLMUsage struct {
	Model     string `json:"model"`
	Calls     int64  `json:"calls"`
	TokensIn  int64  `json:"tokens_in"`
	TokensOut int64  `json:"tokens_out"`
}

// Summary agrège l'activité sur une période.
type Summary struct {
	Since     string         `json:"since"`
	Total     int64          `json:"total"`
	Decisions []Count        `json:"decisions"`
	Statuses  []Count        `json:"statuses"`
	Sources   []Count        `json:"sources"`
	Accounts  []Count        `json:"accounts"`
	Rules     []Count        `json:"rules"`
	Days      []DayStat      `json:"days"`
	Logs      []Count        `json:"logs"`
	State     []AccountState `json:"account_state"`
	LLM       []LLMUsage     `json:"llm"`
}

func counts(ctx context.Context, db *sql.DB, query string, args ...any) ([]Count, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Count{}
	for rows.Next() {
		var c Count
		if err := rows.Scan(&c.Key, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func unixToISO(v sql.NullInt64) string {
	if !v.Valid || v.Int64 <= 0 {
		return ""
	}
	return time.Unix(v.Int64, 0).UTC().Format(time.RFC3339)
}

// Summary calcule les compteurs depuis l'instant since (UTC).
func (s *Store) Summary(ctx context.Context, since time.Time) (*Summary, error) {
	db, info, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	from := since.UTC().Format(time.RFC3339)
	out := &Summary{Since: from, Logs: []Count{}, State: []AccountState{}, LLM: []LLMUsage{}, Days: []DayStat{}}

	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM message_decisions WHERE processed_at >= ?", from).Scan(&out.Total); err != nil {
		return nil, err
	}

	group := func(col, extra string) ([]Count, error) {
		return counts(ctx, db, "SELECT "+col+", COUNT(*) FROM message_decisions WHERE processed_at >= ?"+extra+
			" GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 20", from)
	}
	if out.Decisions, err = group("decision", ""); err != nil {
		return nil, err
	}
	if out.Statuses, err = group("action_status", ""); err != nil {
		return nil, err
	}
	if out.Sources, err = group("decision_source", ""); err != nil {
		return nil, err
	}
	if out.Accounts, err = group("account_id", ""); err != nil {
		return nil, err
	}
	if out.Rules, err = group("rule_id", " AND rule_id IS NOT NULL AND rule_id <> ''"); err != nil {
		return nil, err
	}

	rows, err := db.QueryContext(ctx, `SELECT substr(processed_at,1,10), COUNT(*),
		COALESCE(SUM(action_status='applied'),0), COALESCE(SUM(action_status='failed'),0)
		FROM message_decisions WHERE processed_at >= ? GROUP BY 1 ORDER BY 1`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DayStat
		if err := rows.Scan(&d.Day, &d.Total, &d.Applied, &d.Failed); err != nil {
			return nil, err
		}
		out.Days = append(out.Days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if info.tables["processing_logs"] {
		if out.Logs, err = counts(ctx, db, "SELECT level, COUNT(*) FROM processing_logs WHERE created_at >= ? GROUP BY 1 ORDER BY 2 DESC", from); err != nil {
			return nil, err
		}
	}

	if info.tables["account_state"] {
		srows, err := db.QueryContext(ctx, `SELECT account_id, failures, next_retry_at, last_success_at, COALESCE(last_error,'')
			FROM account_state ORDER BY account_id`)
		if err != nil {
			return nil, err
		}
		defer srows.Close()
		for srows.Next() {
			var a AccountState
			var next, last sql.NullInt64
			if err := srows.Scan(&a.Account, &a.Failures, &next, &last, &a.LastError); err != nil {
				return nil, err
			}
			a.NextRetryAt, a.LastSuccess = unixToISO(next), unixToISO(last)
			out.State = append(out.State, a)
		}
		if err := srows.Err(); err != nil {
			return nil, err
		}
	}

	if info.tables["llm_cache"] {
		lrows, err := db.QueryContext(ctx, `SELECT COALESCE(model,''), COUNT(*), COALESCE(SUM(tokens_in),0), COALESCE(SUM(tokens_out),0)
			FROM llm_cache WHERE created_at >= ? GROUP BY 1 ORDER BY 2 DESC`, from)
		if err != nil {
			return nil, err
		}
		defer lrows.Close()
		for lrows.Next() {
			var u LLMUsage
			if err := lrows.Scan(&u.Model, &u.Calls, &u.TokensIn, &u.TokensOut); err != nil {
				return nil, err
			}
			out.LLM = append(out.LLM, u)
		}
		if err := lrows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
