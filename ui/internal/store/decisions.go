package store

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"strings"
)

// Page décrit la pagination demandée (page numérotée à partir de 1).
type Page struct {
	Page int
	Size int
	Sort string
	Desc bool
}

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

func (p Page) normalized() Page {
	if p.Size <= 0 {
		p.Size = DefaultPageSize
	}
	if p.Size > MaxPageSize {
		p.Size = MaxPageSize
	}
	if p.Page < 1 {
		p.Page = 1
	}
	return p
}

func (p Page) offset() int { return (p.Page - 1) * p.Size }

func pages(total int64, size int) int {
	if total == 0 {
		return 1
	}
	return int((total + int64(size) - 1) / int64(size))
}

// where construit une clause WHERE paramétrée : aucune valeur utilisateur n'entre jamais dans le SQL.
type where struct {
	conds []string
	args  []any
}

func (w *where) add(cond string, args ...any) {
	w.conds = append(w.conds, cond)
	w.args = append(w.args, args...)
}

func (w *where) in(col string, values []string) {
	if len(values) == 0 {
		return
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")
	args := make([]any, len(values))
	for i, v := range values {
		args[i] = v
	}
	w.add(col+" IN ("+marks+")", args...)
}

// like cherche une sous-chaîne (sans tenir compte de la casse ASCII) dans une ou plusieurs expressions.
func (w *where) like(term string, exprs ...string) {
	if term == "" {
		return
	}
	pattern := "%" + escapeLike(term) + "%"
	parts := make([]string, len(exprs))
	args := make([]any, len(exprs))
	for i, e := range exprs {
		parts[i] = e + ` LIKE ? ESCAPE '\'`
		args[i] = pattern
	}
	w.add("("+strings.Join(parts, " OR ")+")", args...)
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (w *where) sql() string {
	if len(w.conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w.conds, " AND ")
}

// DecisionFilter regroupe les critères de recherche des décisions.
type DecisionFilter struct {
	Accounts   []string
	Mailboxes  []string
	Decisions  []string
	Sources    []string
	Rules      []string
	Statuses   []string
	Folders    []string
	Q          string
	Since      string // horodatage UTC ISO 8601 inclus
	Until      string // horodatage UTC ISO 8601 exclu
	MinConf    *float64
	MaxConf    *float64
	WithReason bool
}

// Decision est une ligne de message_decisions, avec son contexte quand le moteur l'a enregistré.
type Decision struct {
	ID            int64    `json:"id"`
	Account       string   `json:"account"`
	Mailbox       string   `json:"mailbox"`
	UID           int64    `json:"uid"`
	UIDValidity   string   `json:"uidvalidity"`
	MessageID     string   `json:"message_id"`
	Source        string   `json:"source"`
	Decision      string   `json:"decision"`
	Rule          string   `json:"rule"`
	Confidence    *float64 `json:"confidence"`
	RulesVersion  string   `json:"rules_version"`
	ProcessedAt   string   `json:"processed_at"`
	ActionType    string   `json:"action_type"`
	Folder        string   `json:"folder"`
	Status        string   `json:"status"`
	ActionMessage string   `json:"action_message"`
	From          string   `json:"from"`
	To            string   `json:"to"`
	Subject       string   `json:"subject"`
	Date          string   `json:"date"`
	Reason        string   `json:"reason"`
	Advisories    []string `json:"advisories"`
}

// DecisionPage est une page de résultats avec le total correspondant aux filtres.
type DecisionPage struct {
	Items []Decision `json:"items"`
	Total int64      `json:"total"`
	Page  int        `json:"page"`
	Size  int        `json:"size"`
	Pages int        `json:"pages"`
}

func (f DecisionFilter) where(info *schemaInfo) where {
	var w where
	w.in("d.account_id", f.Accounts)
	w.in("d.mailbox", f.Mailboxes)
	w.in("d.decision", f.Decisions)
	w.in("d.decision_source", f.Sources)
	w.in("d.rule_id", f.Rules)
	w.in("d.action_status", f.Statuses)
	w.in("d.action_folder", f.Folders)
	w.like(f.Q, info.text("subject"), info.text("from_addr"), info.text("to_addr"), "COALESCE(d.message_id,'')",
		"COALESCE(d.rule_id,'')", "COALESCE(d.action_folder,'')", info.text("reason"))
	if f.Since != "" {
		w.add("d.processed_at >= ?", f.Since)
	}
	if f.Until != "" {
		w.add("d.processed_at < ?", f.Until)
	}
	if f.MinConf != nil {
		w.add("d.confidence >= ?", *f.MinConf)
	}
	if f.MaxConf != nil {
		w.add("d.confidence <= ?", *f.MaxConf)
	}
	if f.WithReason {
		w.add(info.text("reason") + " <> ''")
	}
	return w
}

func (i *schemaInfo) decisionSelect() string {
	return strings.Join([]string{
		"d.id", "d.account_id", "d.mailbox", "d.uid", "d.uidvalidity", "COALESCE(d.message_id,'')",
		"d.decision_source", "d.decision", "COALESCE(d.rule_id,'')", "d.confidence", "d.rules_version",
		"d.processed_at", "COALESCE(d.action_type,'')", "COALESCE(d.action_folder,'')", "d.action_status",
		"COALESCE(d.action_message,'')", i.text("from_addr"), i.text("to_addr"), i.text("subject"),
		i.text("msg_date"), i.text("reason"), i.text("advisories"),
	}, ", ")
}

func (i *schemaInfo) decisionOrder(p Page) string {
	cols := map[string]string{
		"processed_at": "d.processed_at",
		"uid":          "d.uid",
		"account":      "d.account_id",
		"rule":         "d.rule_id",
		"status":       "d.action_status",
		"decision":     "d.decision",
		"confidence":   "d.confidence",
		"subject":      i.text("subject"),
		"from":         i.text("from_addr"),
	}
	col, ok := cols[p.Sort]
	if !ok {
		col = "d.processed_at"
	}
	dir := "ASC"
	if p.Desc {
		dir = "DESC"
	}
	return " ORDER BY " + col + " " + dir + ", d.id " + dir
}

func scanDecision(rows interface{ Scan(...any) error }) (Decision, error) {
	var d Decision
	var conf sql.NullFloat64
	var advisories string
	err := rows.Scan(&d.ID, &d.Account, &d.Mailbox, &d.UID, &d.UIDValidity, &d.MessageID, &d.Source, &d.Decision,
		&d.Rule, &conf, &d.RulesVersion, &d.ProcessedAt, &d.ActionType, &d.Folder, &d.Status, &d.ActionMessage,
		&d.From, &d.To, &d.Subject, &d.Date, &d.Reason, &advisories)
	if err != nil {
		return d, err
	}
	if conf.Valid {
		v := conf.Float64
		d.Confidence = &v
	}
	d.Advisories = []string{}
	for _, a := range strings.Split(advisories, ",") {
		if a = strings.TrimSpace(a); a != "" {
			d.Advisories = append(d.Advisories, a)
		}
	}
	return d, nil
}

// Decisions retourne une page de décisions filtrées.
func (s *Store) Decisions(ctx context.Context, f DecisionFilter, p Page) (*DecisionPage, error) {
	db, info, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	p = p.normalized()
	w := f.where(info)

	var total int64
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM message_decisions d"+w.sql(), w.args...).Scan(&total); err != nil {
		return nil, err
	}

	query := "SELECT " + info.decisionSelect() + " FROM message_decisions d" + w.sql() + info.decisionOrder(p) +
		" LIMIT ? OFFSET ?"
	args := append(append([]any{}, w.args...), p.Size, p.offset())
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := &DecisionPage{Items: []Decision{}, Total: total, Page: p.Page, Size: p.Size, Pages: pages(total, p.Size)}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, d)
	}
	return out, rows.Err()
}

// csvCell neutralise l'injection de formules lors de l'ouverture du CSV dans un tableur.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// WriteDecisionsCSV écrit au plus max décisions filtrées, sans les charger toutes en mémoire.
func (s *Store) WriteDecisionsCSV(ctx context.Context, f DecisionFilter, p Page, max int, out io.Writer) error {
	db, info, err := s.conn(ctx)
	if err != nil {
		return err
	}
	w := f.where(info)
	p.Page, p.Size = 1, max
	query := "SELECT " + info.decisionSelect() + " FROM message_decisions d" + w.sql() + info.decisionOrder(p) + " LIMIT ?"
	rows, err := db.QueryContext(ctx, query, append(append([]any{}, w.args...), max)...)
	if err != nil {
		return err
	}
	defer rows.Close()

	cw := csv.NewWriter(out)
	header := []string{"id", "date_traitement", "compte", "boite", "uid", "message_id", "de", "a", "sujet", "date_message",
		"decision", "source", "regle", "confiance", "dossier", "statut", "message_action", "raison", "regles_indicatives"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return err
		}
		conf := ""
		if d.Confidence != nil {
			conf = fmt.Sprintf("%.2f", *d.Confidence)
		}
		record := []string{fmt.Sprint(d.ID), d.ProcessedAt, d.Account, d.Mailbox, fmt.Sprint(d.UID), d.MessageID, d.From,
			d.To, d.Subject, d.Date, d.Decision, d.Source, d.Rule, conf, d.Folder, d.Status, d.ActionMessage, d.Reason,
			strings.Join(d.Advisories, ",")}
		for i := range record {
			record[i] = csvCell(record[i])
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

// LogEntry est une ligne du journal de traitement.
type LogEntry struct {
	ID        int64  `json:"id"`
	Account   string `json:"account"`
	Mailbox   string `json:"mailbox"`
	UID       *int64 `json:"uid"`
	Level     string `json:"level"`
	Event     string `json:"event"`
	Details   string `json:"details"`
	CreatedAt string `json:"created_at"`
}

// LLMEntry est une classification conservée par le moteur pour un Message-ID.
type LLMEntry struct {
	Model      string   `json:"model"`
	Category   string   `json:"category"`
	Confidence *float64 `json:"confidence"`
	Reason     string   `json:"reason"`
	TokensIn   int64    `json:"tokens_in"`
	TokensOut  int64    `json:"tokens_out"`
	CreatedAt  string   `json:"created_at"`
}

// DecisionDetail ajoute à une décision son contexte : journal du message, LLM, historique du même Message-ID.
type DecisionDetail struct {
	Decision Decision   `json:"decision"`
	Logs     []LogEntry `json:"logs"`
	LLM      []LLMEntry `json:"llm"`
	History  []Decision `json:"history"`
	UndoneAt string     `json:"undone_at"`
}

func (s *Store) Decision(ctx context.Context, id int64) (*DecisionDetail, error) {
	db, info, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, "SELECT "+info.decisionSelect()+" FROM message_decisions d WHERE d.id = ?", id)
	d, err := scanDecision(row)
	if err != nil {
		return nil, err
	}
	out := &DecisionDetail{Decision: d, Logs: []LogEntry{}, LLM: []LLMEntry{}, History: []Decision{}}

	if info.tables["processing_logs"] {
		rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(account_id,''), COALESCE(mailbox,''), uid, level, event,
			COALESCE(details,''), created_at FROM processing_logs WHERE account_id = ? AND mailbox = ? AND uid = ?
			ORDER BY id LIMIT 200`, d.Account, d.Mailbox, d.UID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanLog(rows)
			if err != nil {
				return nil, err
			}
			out.Logs = append(out.Logs, e)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if d.MessageID == "" {
		return out, nil
	}

	if info.tables["llm_cache"] {
		rows, err := db.QueryContext(ctx, `SELECT COALESCE(model,''), category, confidence, COALESCE(reason,''),
			COALESCE(tokens_in,0), COALESCE(tokens_out,0), created_at FROM llm_cache WHERE message_id = ?
			ORDER BY created_at DESC LIMIT 20`, d.MessageID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var e LLMEntry
			var conf sql.NullFloat64
			if err := rows.Scan(&e.Model, &e.Category, &conf, &e.Reason, &e.TokensIn, &e.TokensOut, &e.CreatedAt); err != nil {
				return nil, err
			}
			if conf.Valid {
				v := conf.Float64
				e.Confidence = &v
			}
			out.LLM = append(out.LLM, e)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if info.tables["undone_messages"] {
		err := db.QueryRowContext(ctx, `SELECT undone_at FROM undone_messages WHERE account_id = ? AND message_id = ?`,
			d.Account, d.MessageID).Scan(&out.UndoneAt)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
	}

	rows, err := db.QueryContext(ctx, "SELECT "+info.decisionSelect()+
		" FROM message_decisions d WHERE d.account_id = ? AND d.message_id = ? AND d.id <> ? ORDER BY d.processed_at DESC LIMIT 20",
		d.Account, d.MessageID, d.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out.History = append(out.History, h)
	}
	return out, rows.Err()
}

func scanLog(rows interface{ Scan(...any) error }) (LogEntry, error) {
	var e LogEntry
	var uid sql.NullInt64
	if err := rows.Scan(&e.ID, &e.Account, &e.Mailbox, &uid, &e.Level, &e.Event, &e.Details, &e.CreatedAt); err != nil {
		return e, err
	}
	if uid.Valid {
		v := uid.Int64
		e.UID = &v
	}
	return e, nil
}

// LogFilter regroupe les critères de recherche du journal.
type LogFilter struct {
	Accounts []string
	Levels   []string
	Events   []string
	Mailbox  string
	UID      *int64
	Q        string
	Since    string
	Until    string
}

type LogPage struct {
	Items []LogEntry `json:"items"`
	Total int64      `json:"total"`
	Page  int        `json:"page"`
	Size  int        `json:"size"`
	Pages int        `json:"pages"`
}

func (s *Store) Logs(ctx context.Context, f LogFilter, p Page) (*LogPage, error) {
	db, info, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	p = p.normalized()
	out := &LogPage{Items: []LogEntry{}, Page: p.Page, Size: p.Size, Pages: 1}
	if !info.tables["processing_logs"] {
		return out, nil
	}

	var w where
	w.in("account_id", f.Accounts)
	w.in("level", f.Levels)
	w.in("event", f.Events)
	if f.Mailbox != "" {
		w.add("mailbox = ?", f.Mailbox)
	}
	if f.UID != nil {
		w.add("uid = ?", *f.UID)
	}
	w.like(f.Q, "COALESCE(details,'')", "event")
	if f.Since != "" {
		w.add("created_at >= ?", f.Since)
	}
	if f.Until != "" {
		w.add("created_at < ?", f.Until)
	}

	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM processing_logs"+w.sql(), w.args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	out.Pages = pages(out.Total, p.Size)

	dir := "ASC"
	if p.Desc {
		dir = "DESC"
	}
	query := `SELECT id, COALESCE(account_id,''), COALESCE(mailbox,''), uid, level, event, COALESCE(details,''), created_at
		FROM processing_logs` + w.sql() + " ORDER BY created_at " + dir + ", id " + dir + " LIMIT ? OFFSET ?"
	rows, err := db.QueryContext(ctx, query, append(append([]any{}, w.args...), p.Size, p.offset())...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanLog(rows)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, e)
	}
	return out, rows.Err()
}
