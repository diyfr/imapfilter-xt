package server

import (
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"imapfilter-xt/ui/internal/store"
)

const (
	testLogin    = "admin"
	testPassword = "s3cret-pass"
)

func init() { failureDelay = 0 }

func testStatic() fs.FS {
	return fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>t</title>")},
		"app.js":     &fstest.MapFile{Data: []byte("// js")},
		"login.html": &fstest.MapFile{Data: []byte("<!doctype html><title>login</title>")},
		"login.js":   &fstest.MapFile{Data: []byte("// login")},
		"lib.js":     &fstest.MapFile{Data: []byte("// lib")},
		"style.css":  &fstest.MapFile{Data: []byte("body{}")},
	}
}

func newTestServer(t *testing.T, withDB bool) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mailfilter.sqlite3")
	if withDB {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, q := range []string{
			`PRAGMA journal_mode=WAL`,
			`CREATE TABLE message_decisions(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT NOT NULL, mailbox TEXT NOT NULL, uidvalidity TEXT NOT NULL, uid INTEGER NOT NULL, message_id TEXT, decision_source TEXT NOT NULL, decision TEXT NOT NULL, rule_id TEXT, confidence REAL, rules_version TEXT NOT NULL, processed_at TEXT NOT NULL, action_type TEXT, action_folder TEXT, action_status TEXT NOT NULL DEFAULT 'not_required', action_message TEXT, from_addr TEXT, to_addr TEXT, subject TEXT, msg_date TEXT, reason TEXT, advisories TEXT)`,
			`CREATE TABLE processing_logs(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT, mailbox TEXT, uid INTEGER, level TEXT NOT NULL, event TEXT NOT NULL, details TEXT, created_at TEXT NOT NULL)`,
			`INSERT INTO message_decisions(account_id,mailbox,uidvalidity,uid,message_id,decision_source,decision,rule_id,rules_version,processed_at,action_folder,action_status,subject) VALUES('a','INBOX','1',1,'<m@x>','rule','move','r1','v','2026-12-01T10:00:00Z','F','applied','Bonjour <script>alert(1)</script>')`,
			`INSERT INTO message_decisions(account_id,mailbox,uidvalidity,uid,decision_source,decision,rules_version,processed_at,action_status) VALUES('a','INBOX','1',2,'rules','none','v','2026-12-02T10:00:00Z','not_required')`,
			`INSERT INTO processing_logs(account_id,mailbox,uid,level,event,details,created_at) VALUES('a','INBOX',1,'INFO','decision','ok','2026-12-01T10:00:00Z')`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	u, _ := url.Parse("https://mail.example.org")
	st := store.New(path)
	t.Cleanup(func() { st.Close() })
	return New(Config{PublicURL: u, Login: testLogin, Password: testPassword}, st, testStatic()), path
}

func do(t *testing.T, s *Server, method, target string, mod func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "192.0.2.10:4000"
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func authed(r *http.Request) { r.SetBasicAuth(testLogin, testPassword) }

func TestAuthentication(t *testing.T) {
	s, _ := newTestServer(t, true)

	if rec := do(t, s, "GET", "/healthz", nil); rec.Code != 200 {
		t.Fatalf("healthz doit être public : %d", rec.Code)
	}
	for _, target := range []string{"/", "/api/decisions", "/api/summary", "/api/decisions.csv", "/app.js"} {
		rec := do(t, s, "GET", target, nil)
		if rec.Code != 401 || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic") {
			t.Errorf("%s sans identifiants : %d", target, rec.Code)
		}
	}
	rec := do(t, s, "GET", "/api/decisions", func(r *http.Request) { r.SetBasicAuth(testLogin, "mauvais") })
	if rec.Code != 401 {
		t.Fatalf("mauvais mot de passe : %d", rec.Code)
	}
	rec = do(t, s, "GET", "/api/decisions", func(r *http.Request) { r.SetBasicAuth("autre", testPassword) })
	if rec.Code != 401 {
		t.Fatalf("mauvais identifiant : %d", rec.Code)
	}
	if rec := do(t, s, "GET", "/api/decisions", authed); rec.Code != 200 {
		t.Fatalf("identifiants valides : %d", rec.Code)
	}
}

func TestBruteForceLockout(t *testing.T) {
	s, _ := newTestServer(t, true)
	bad := func(r *http.Request) { r.SetBasicAuth(testLogin, "x") }
	for i := 0; i < maxFailures; i++ {
		if rec := do(t, s, "GET", "/api/decisions", bad); rec.Code != 401 {
			t.Fatalf("tentative %d : %d", i, rec.Code)
		}
	}
	if rec := do(t, s, "GET", "/api/decisions", authed); rec.Code != 429 {
		t.Fatalf("adresse bloquée : %d", rec.Code)
	}
	other := func(r *http.Request) { authed(r); r.RemoteAddr = "198.51.100.7:1" }
	if rec := do(t, s, "GET", "/api/decisions", other); rec.Code != 200 {
		t.Fatalf("une autre adresse ne doit pas être bloquée : %d", rec.Code)
	}
}

func TestLimiterWindow(t *testing.T) {
	l := newLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < maxFailures; i++ {
		l.fail("ip")
	}
	if !l.blocked("ip") {
		t.Fatal("doit être bloqué")
	}
	now = now.Add(failureWindow + time.Second)
	if l.blocked("ip") {
		t.Fatal("le blocage doit expirer")
	}
}

func TestCORS(t *testing.T) {
	s, _ := newTestServer(t, true)

	rec := do(t, s, "GET", "/api/decisions", func(r *http.Request) { authed(r); r.Header.Set("Origin", "https://mail.example.org") })
	if rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != "https://mail.example.org" ||
		rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("origine autorisée : %d %v", rec.Code, rec.Header())
	}

	rec = do(t, s, "GET", "/api/decisions", func(r *http.Request) { authed(r); r.Header.Set("Origin", "https://evil.example") })
	if rec.Code != 403 || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("origine étrangère : %d %v", rec.Code, rec.Header())
	}

	rec = do(t, s, "OPTIONS", "/api/decisions", func(r *http.Request) {
		r.Header.Set("Origin", "https://mail.example.org")
		r.Header.Set("Access-Control-Request-Method", "GET")
	})
	if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Methods") != "GET, POST, PUT, OPTIONS" {
		t.Fatalf("préflight sans authentification : %d %v", rec.Code, rec.Header())
	}
	rec = do(t, s, "OPTIONS", "/api/decisions", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if rec.Code != 403 {
		t.Fatalf("préflight étranger : %d", rec.Code)
	}

	// Même origine que l'hôte de la requête (accès direct) : pas d'en-têtes CORS, mais accepté.
	rec = do(t, s, "GET", "/api/decisions", func(r *http.Request) { authed(r); r.Header.Set("Origin", "http://example.com"); r.Host = "example.com" })
	if rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("même origine : %d %v", rec.Code, rec.Header())
	}
}

func TestReadOnlyMethodsAndHeaders(t *testing.T) {
	s, _ := newTestServer(t, true)
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if rec := do(t, s, m, "/api/decisions", authed); rec.Code != 405 {
			t.Errorf("%s doit être refusé : %d", m, rec.Code)
		}
	}
	rec := do(t, s, "GET", "/api/decisions", authed)
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("en-têtes de sécurité : %v", rec.Header())
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("JSON invalide : %v\n%s", err, rec.Body.String())
	}
}

func TestAPIEndpoints(t *testing.T) {
	s, _ := newTestServer(t, true)

	var page store.DecisionPage
	rec := do(t, s, "GET", "/api/decisions?size=1&page=2&sort=processed_at&dir=asc&account=a&status=applied,not_required", authed)
	decode(t, rec, &page)
	if rec.Code != 200 || page.Total != 2 || page.Pages != 2 || len(page.Items) != 1 || page.Items[0].UID != 2 {
		t.Fatalf("décisions : %d %+v", rec.Code, page)
	}

	rec = do(t, s, "GET", "/api/decisions?q="+url.QueryEscape("<script>"), authed)
	decode(t, rec, &page)
	if page.Total != 1 || page.Items[0].Subject != "Bonjour <script>alert(1)</script>" {
		t.Fatalf("recherche : %+v", page)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("type de contenu : %s", ct)
	}

	var detail store.DecisionDetail
	rec = do(t, s, "GET", "/api/decisions/1", authed)
	decode(t, rec, &detail)
	if rec.Code != 200 || len(detail.Logs) != 1 {
		t.Fatalf("détail : %d %+v", rec.Code, detail)
	}

	var logs store.LogPage
	rec = do(t, s, "GET", "/api/logs?level=INFO&uid=1", authed)
	decode(t, rec, &logs)
	if logs.Total != 1 {
		t.Fatalf("journal : %+v", logs)
	}

	var facets store.Facets
	decode(t, do(t, s, "GET", "/api/facets", authed), &facets)
	if len(facets.Accounts) != 1 {
		t.Fatalf("facettes : %+v", facets)
	}

	rec = do(t, s, "GET", "/api/summary?days=3650", authed)
	if rec.Code != 400 {
		t.Fatalf("période hors limites : %d", rec.Code)
	}
	var sum summaryResponse
	rec = do(t, s, "GET", "/api/summary?days=365", authed)
	decode(t, rec, &sum)
	if rec.Code != 200 || sum.Summary == nil {
		t.Fatalf("synthèse : %d %s", rec.Code, rec.Body.String())
	}
}

func TestInvalidParameters(t *testing.T) {
	s, _ := newTestServer(t, true)
	for _, target := range []string{
		"/api/decisions?page=0", "/api/decisions?page=abc", "/api/decisions?size=1000", "/api/decisions?dir=sideways",
		"/api/decisions?since=hier", "/api/decisions?min_conf=2", "/api/logs?uid=x", "/api/logs?until=32-13-2026",
		"/api/decisions/abc", "/api/decisions/0", "/api/decisions.csv?size=0",
	} {
		if rec := do(t, s, "GET", target, authed); rec.Code != 400 {
			t.Errorf("%s : %d au lieu de 400 (%s)", target, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, s, "GET", "/api/decisions/12345", authed); rec.Code != 404 {
		t.Errorf("décision inconnue : %d", rec.Code)
	}
}

func TestDatabaseUnavailable(t *testing.T) {
	s, _ := newTestServer(t, false)
	rec := do(t, s, "GET", "/api/decisions", authed)
	if rec.Code != 503 {
		t.Fatalf("base absente : %d", rec.Code)
	}
	if rec := do(t, s, "GET", "/healthz", nil); rec.Code != 200 {
		t.Fatalf("healthz indépendant de la base : %d", rec.Code)
	}
}

func TestCSV(t *testing.T) {
	s, _ := newTestServer(t, true)
	rec := do(t, s, "GET", "/api/decisions.csv?status=applied", authed)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.HasPrefix(body, "\xEF\xBB\xBFid,") ||
		strings.Count(body, "\n") != 2 {
		t.Fatalf("export CSV : %d %q", rec.Code, body)
	}
	if rec := do(t, newServerWithoutDB(t), "GET", "/api/decisions.csv", authed); rec.Code != 503 {
		t.Fatalf("CSV sans base : %d", rec.Code)
	}
}

func newServerWithoutDB(t *testing.T) *Server {
	s, _ := newTestServer(t, false)
	return s
}

func TestLastRun(t *testing.T) {
	dir := t.TempDir()
	if readLastRun(dir) != nil {
		t.Fatal("fichier absent")
	}
	os.WriteFile(filepath.Join(dir, "last_run"), []byte("1796000000 2 1 0\n"), 0o600)
	lr := readLastRun(dir)
	if lr == nil || lr.OK != 2 || lr.Failed != 1 || lr.At != time.Unix(1796000000, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("last_run : %+v", lr)
	}
	os.WriteFile(filepath.Join(dir, "last_run"), []byte("garbage"), 0o600)
	if readLastRun(dir) != nil {
		t.Fatal("contenu invalide")
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	good := map[string]string{"MAILFILTER_UI_URL": "https://mail.example.org", "MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b"}
	cfg, err := ConfigFromEnv(env(good))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountsPath != "" {
		t.Fatalf("chemin accounts.yaml inattendu sans variable : %q", cfg.AccountsPath)
	}
	good["MAILFILTER_ACCOUNTS"] = "/config/accounts.yaml"
	cfg, err = ConfigFromEnv(env(good))
	if err != nil || cfg.AccountsPath != "/config/accounts.yaml" {
		t.Fatalf("MAILFILTER_ACCOUNTS : %q, %v", cfg.AccountsPath, err)
	}
	for name, mod := range map[string]func(map[string]string){
		"url absente":       func(m map[string]string) { delete(m, "MAILFILTER_UI_URL") },
		"url sans schéma":   func(m map[string]string) { m["MAILFILTER_UI_URL"] = "mail.example.org" },
		"schéma ftp":        func(m map[string]string) { m["MAILFILTER_UI_URL"] = "ftp://x" },
		"identifiant vide":  func(m map[string]string) { delete(m, "MAILFILTER_UI_LOGIN") },
		"mot de passe vide": func(m map[string]string) { delete(m, "MAILFILTER_UI_PASSWORD") },
	} {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		mod(m)
		if _, err := ConfigFromEnv(env(m)); err == nil {
			t.Errorf("%s : une erreur est attendue", name)
		}
	}
}
