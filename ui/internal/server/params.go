package server

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"imapfilter-xt/ui/internal/store"
)

const (
	maxValues   = 20
	maxValueLen = 200
	maxQueryLen = 200
)

// multi lit un critère à valeurs multiples : paramètre répété ou séparé par des virgules.
func multi(q url.Values, key string) []string {
	var out []string
	for _, raw := range q[key] {
		for _, v := range strings.Split(raw, ",") {
			v = strings.TrimSpace(v)
			if v == "" || len(v) > maxValueLen {
				continue
			}
			out = append(out, v)
			if len(out) == maxValues {
				return out
			}
		}
	}
	return out
}

func text(q url.Values, key string) string {
	v := strings.TrimSpace(q.Get(key))
	if len(v) > maxQueryLen {
		v = v[:maxQueryLen]
	}
	return v
}

// parseTime accepte AAAA-MM-JJ ou RFC 3339. Une date seule vaut minuit UTC ; pour une borne
// haute (exclusive) elle désigne la fin de la journée.
func parseTime(v string, upper bool) (string, error) {
	if v == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		if upper {
			t = t.Add(time.Second)
		}
		return t.UTC().Format(time.RFC3339), nil
	}
	t, err := time.Parse("2006-01-02", v)
	if err != nil {
		return "", fmt.Errorf("date invalide %q (AAAA-MM-JJ ou RFC 3339)", v)
	}
	if upper {
		t = t.AddDate(0, 0, 1)
	}
	return t.UTC().Format(time.RFC3339), nil
}

func parseFloat(q url.Values, key string) (*float64, error) {
	v := strings.TrimSpace(q.Get(key))
	if v == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 || f > 1 {
		return nil, fmt.Errorf("%s doit être un nombre entre 0 et 1", key)
	}
	return &f, nil
}

func parsePage(q url.Values, defaultSort string) (store.Page, error) {
	p := store.Page{Page: 1, Size: store.DefaultPageSize, Sort: defaultSort, Desc: true}
	var err error
	if v := q.Get("page"); v != "" {
		if p.Page, err = strconv.Atoi(v); err != nil || p.Page < 1 || p.Page > 1_000_000 {
			return p, fmt.Errorf("page invalide")
		}
	}
	if v := q.Get("size"); v != "" {
		if p.Size, err = strconv.Atoi(v); err != nil || p.Size < 1 || p.Size > store.MaxPageSize {
			return p, fmt.Errorf("size doit être compris entre 1 et %d", store.MaxPageSize)
		}
	}
	if v := q.Get("sort"); v != "" {
		p.Sort = v
	}
	switch q.Get("dir") {
	case "", "desc":
	case "asc":
		p.Desc = false
	default:
		return p, fmt.Errorf("dir doit être asc ou desc")
	}
	return p, nil
}

func parseDecisionFilter(q url.Values) (store.DecisionFilter, error) {
	f := store.DecisionFilter{
		Accounts:  multi(q, "account"),
		Mailboxes: multi(q, "mailbox"),
		Decisions: multi(q, "decision"),
		Sources:   multi(q, "source"),
		Rules:     multi(q, "rule"),
		Statuses:  multi(q, "status"),
		Folders:   multi(q, "folder"),
		Q:         text(q, "q"),
	}
	var err error
	if f.Since, err = parseTime(q.Get("since"), false); err != nil {
		return f, err
	}
	if f.Until, err = parseTime(q.Get("until"), true); err != nil {
		return f, err
	}
	if f.MinConf, err = parseFloat(q, "min_conf"); err != nil {
		return f, err
	}
	if f.MaxConf, err = parseFloat(q, "max_conf"); err != nil {
		return f, err
	}
	f.WithReason = q.Get("with_reason") == "1"
	return f, nil
}

func parseLogFilter(q url.Values) (store.LogFilter, error) {
	f := store.LogFilter{
		Accounts: multi(q, "account"),
		Levels:   multi(q, "level"),
		Events:   multi(q, "event"),
		Mailbox:  text(q, "mailbox"),
		Q:        text(q, "q"),
	}
	var err error
	if v := q.Get("uid"); v != "" {
		uid, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || uid < 0 {
			return f, fmt.Errorf("uid invalide")
		}
		f.UID = &uid
	}
	if f.Since, err = parseTime(q.Get("since"), false); err != nil {
		return f, err
	}
	if f.Until, err = parseTime(q.Get("until"), true); err != nil {
		return f, err
	}
	return f, nil
}
