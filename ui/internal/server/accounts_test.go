package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"imapfilter-xt/ui/internal/store"
)

func newAccountsAPIServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	u, _ := url.Parse("https://mail.example.org")
	st := store.New(filepath.Join(dir, "absent.sqlite3"))
	t.Cleanup(func() { st.Close() })
	s := New(Config{
		PublicURL:    u,
		Login:        testLogin,
		Password:     testPassword,
		AccountsPath: path,
	}, st, testStatic())
	clock := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s.accounts.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	return s, path
}

func accountsDoc() map[string]any {
	return map[string]any{
		"version": 1,
		"accounts": []any{
			map[string]any{
				"id":         "personal",
				"server":     "imap.example.org",
				"username":   "person@example.org",
				"ssl":        true,
				"mailbox":    "INBOX",
				"secret_env": "MAILFILTER_IMAP_PERSONAL",
			},
		},
	}
}

func TestAccountsAPIFileLifecycle(t *testing.T) {
	s, path := newAccountsAPIServer(t)
	rec := send(t, s, "GET", "/api/accounts", nil, nil)
	var state accountsState
	decode(t, rec, &state)
	if rec.Code != http.StatusOK || !state.Available || state.Exists || !state.Writable || state.Revision != "absent" {
		t.Fatalf("configuration absente : %d %+v", rec.Code, state)
	}

	var validation accountsValidateResponse
	rec = send(t, s, "POST", "/api/accounts/validate", map[string]any{"doc": accountsDoc()}, nil)
	decode(t, rec, &validation)
	if rec.Code != http.StatusOK || !validation.OK || !strings.Contains(validation.YAML, "accounts:") {
		t.Fatalf("validation : %d %+v", rec.Code, validation)
	}

	rec = send(t, s, "PUT", "/api/accounts", map[string]any{"doc": accountsDoc(), "revision": "absent"}, nil)
	var saved accountsSaveResponse
	decode(t, rec, &saved)
	if rec.Code != http.StatusOK || saved.Revision == "" || saved.Backup != "" {
		t.Fatalf("première écriture : %d %s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != saved.YAML || !strings.Contains(string(data), `username: "person@example.org"`) {
		t.Fatalf("YAML écrit : %v %q", err, data)
	}

	rec = send(t, s, "GET", "/api/accounts", nil, nil)
	decode(t, rec, &state)
	if rec.Code != http.StatusOK || !state.Exists || state.Revision != saved.Revision || len(state.Issues) != 0 {
		t.Fatalf("relecture : %d %+v", rec.Code, state)
	}

	rec = send(t, s, "PUT", "/api/accounts", map[string]any{"doc": accountsDoc(), "revision": saved.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != http.StatusOK || !saved.Unchanged || saved.Backup != "" {
		t.Fatalf("configuration identique : %d %+v", rec.Code, saved)
	}

	updated := accountsDoc()
	account := updated["accounts"].([]any)[0].(map[string]any)
	account["mailbox"] = "Archive"
	rec = send(t, s, "PUT", "/api/accounts", map[string]any{"doc": updated, "revision": saved.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != http.StatusOK || saved.Backup == "" {
		t.Fatalf("mise à jour : %d %s", rec.Code, rec.Body.String())
	}
	backup, err := os.ReadFile(filepath.Join(path+".history", saved.Backup))
	if err != nil || string(backup) != string(data) {
		t.Fatalf("sauvegarde : %v %q", err, backup)
	}

	rec = send(t, s, "PUT", "/api/accounts", map[string]any{"doc": accountsDoc(), "revision": "stale"}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("révision périmée : %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(path); string(got) != saved.YAML {
		t.Fatal("le conflit ne doit pas écraser le fichier")
	}
}

func TestAccountsAPIRejectsInvalidConfigAndProtectsWrites(t *testing.T) {
	s, path := newAccountsAPIServer(t)
	bad := accountsDoc()
	bad["accounts"].([]any)[0].(map[string]any)["secret_env"] = "password-value"
	rec := send(t, s, "POST", "/api/accounts/validate", map[string]any{"doc": bad}, nil)
	var validation accountsValidateResponse
	decode(t, rec, &validation)
	if rec.Code != http.StatusOK || validation.OK || len(validation.Issues) == 0 {
		t.Fatalf("configuration invalide : %d %+v", rec.Code, validation)
	}
	rec = send(t, s, "PUT", "/api/accounts", map[string]any{"doc": bad, "revision": "absent"}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("écriture invalide : %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("la configuration invalide ne doit pas être écrite : %v", err)
	}

	rec = send(t, s, "POST", "/api/accounts/validate", map[string]any{"doc": accountsDoc()},
		func(r *http.Request) { r.Header.Del(writeHeaderName) })
	if rec.Code != http.StatusForbidden {
		t.Fatalf("validation sans en-tête anti-CSRF : %d", rec.Code)
	}
}

func TestAccountsAPIDoesNotReturnUnknownSecretFields(t *testing.T) {
	s, path := newAccountsAPIServer(t)
	raw := []byte(`version: 1
accounts:
  - id: personal
    server: imap.example.org
    username: user@example.org
    mailbox: INBOX
    secret_env: MAILFILTER_IMAP_PERSONAL
    password: top-secret
`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := send(t, s, "GET", "/api/accounts", nil, nil)
	if strings.Contains(rec.Body.String(), "top-secret") {
		t.Fatal("un secret inconnu du YAML ne doit pas être renvoyé par l'API")
	}
	var state accountsState
	decode(t, rec, &state)
	if rec.Code != http.StatusOK || len(state.Issues) == 0 || state.Doc == nil || state.YAML != "" {
		t.Fatalf("configuration invalide : %d %+v", rec.Code, state)
	}
}

func TestAccountsAPIUnavailable(t *testing.T) {
	dir := t.TempDir()
	u, _ := url.Parse("https://mail.example.org")
	st := store.New(filepath.Join(dir, "absent.sqlite3"))
	t.Cleanup(func() { st.Close() })
	s := New(Config{PublicURL: u, Login: testLogin, Password: testPassword}, st, testStatic())
	rec := send(t, s, "GET", "/api/accounts", nil, nil)
	var state accountsState
	decode(t, rec, &state)
	if rec.Code != http.StatusOK || state.Available || !strings.Contains(state.Reason, "MAILFILTER_ACCOUNTS") {
		t.Fatalf("éditeur désactivé : %d %+v", rec.Code, state)
	}
}
