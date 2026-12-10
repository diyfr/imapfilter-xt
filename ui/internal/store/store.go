// Package store donne un accès en lecture seule à la base SQLite du moteur mailfilter.
package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ErrUnavailable est retournée tant que la base n'existe pas (le moteur n'a pas encore tourné).
var ErrUnavailable = errors.New("base de données indisponible")

const schemaTTL = 30 * time.Second

// schemaInfo décrit ce que la base contient réellement : le moteur peut être plus ancien que l'interface.
type schemaInfo struct {
	decisionCols map[string]bool
	tables       map[string]bool
}

// Store ouvre la base à la demande, en lecture seule.
type Store struct {
	path     string
	mu       sync.Mutex
	db       *sql.DB
	schema   *schemaInfo
	schemaAt time.Time
}

func New(path string) *Store {
	return &Store{path: path}
}

// Dir est le dossier de la base (où le moteur écrit aussi son fichier d'état).
func (s *Store) Dir() string {
	return filepath.Dir(s.path)
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func dsn(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	return u.String(), nil
}

func (s *Store) conn(ctx context.Context) (*sql.DB, *schemaInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		if _, err := os.Stat(s.path); err != nil {
			return nil, nil, ErrUnavailable
		}
		name, err := dsn(s.path)
		if err != nil {
			return nil, nil, err
		}
		db, err := sql.Open("sqlite", name)
		if err != nil {
			return nil, nil, err
		}
		db.SetMaxOpenConns(4)
		db.SetConnMaxIdleTime(time.Minute)
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			return nil, nil, ErrUnavailable
		}
		s.db = db
		s.schema = nil
	}

	if s.schema == nil || time.Since(s.schemaAt) > schemaTTL {
		info, err := loadSchema(ctx, s.db)
		if err != nil {
			return nil, nil, ErrUnavailable
		}
		s.schema = info
		s.schemaAt = time.Now()
	}
	return s.db, s.schema, nil
}

func loadSchema(ctx context.Context, db *sql.DB) (*schemaInfo, error) {
	info := &schemaInfo{decisionCols: map[string]bool{}, tables: map[string]bool{}}

	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		info.tables[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if !info.tables["message_decisions"] {
		return nil, ErrUnavailable
	}

	cols, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('message_decisions')`)
	if err != nil {
		return nil, err
	}
	defer cols.Close()
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			return nil, err
		}
		info.decisionCols[name] = true
	}
	return info, cols.Err()
}

// text retourne l'expression SQL d'une colonne texte de message_decisions, vide si la colonne n'existe pas encore.
func (i *schemaInfo) text(col string) string {
	if i.decisionCols[col] {
		return "COALESCE(d." + col + ",'')"
	}
	return "''"
}
