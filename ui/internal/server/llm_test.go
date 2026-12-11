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

func newLLMAPIServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "llm.yaml")
	u, _ := url.Parse("https://mail.example.org")
	st := store.New(filepath.Join(dir, "absent.sqlite3"))
	t.Cleanup(func() { st.Close() })
	s := New(Config{
		PublicURL: u,
		Login:     testLogin,
		Password:  testPassword,
		LLMPath:   path,
	}, st, testStatic())
	clock := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s.llm.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	return s, path
}

func llmDoc() map[string]any {
	return map[string]any{
		"version": 1,
		"enabled": true,
		"url":     "https://llm.example.org/v1/chat/completions",
		"models":  []any{"qwen3.5-9b"},
		"categories": []any{
			map[string]any{"name": "newsletters", "folder": "Newsletters", "action": "move"},
		},
	}
}

func TestLLMAPIFileLifecycle(t *testing.T) {
	s, path := newLLMAPIServer(t)
	rec := send(t, s, "GET", "/api/llm", nil, nil)
	var state llmState
	decode(t, rec, &state)
	if rec.Code != 200 || !state.Available || state.Exists || !state.Writable || state.Revision != "absent" {
		t.Fatalf("configuration absente : %d %+v", rec.Code, state)
	}

	var validation llmValidateResponse
	rec = send(t, s, "POST", "/api/llm/validate", map[string]any{"doc": llmDoc()}, nil)
	decode(t, rec, &validation)
	if rec.Code != 200 || !validation.OK || !strings.Contains(validation.YAML, "url:") {
		t.Fatalf("validation : %d %+v", rec.Code, validation)
	}

	rec = send(t, s, "PUT", "/api/llm", map[string]any{"doc": llmDoc(), "revision": "absent"}, nil)
	var saved llmSaveResponse
	decode(t, rec, &saved)
	if rec.Code != 200 || saved.Revision == "" || saved.Backup != "" {
		t.Fatalf("première écriture : %d %s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != saved.YAML || !strings.Contains(string(data), `name: "newsletters"`) {
		t.Fatalf("YAML écrit : %v %q", err, data)
	}

	rec = send(t, s, "GET", "/api/llm", nil, nil)
	decode(t, rec, &state)
	if rec.Code != 200 || !state.Exists || state.Revision != saved.Revision || len(state.Issues) != 0 {
		t.Fatalf("relecture : %d %+v", rec.Code, state)
	}

	rec = send(t, s, "PUT", "/api/llm", map[string]any{"doc": llmDoc(), "revision": saved.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != 200 || !saved.Unchanged || saved.Backup != "" {
		t.Fatalf("configuration identique : %d %+v", rec.Code, saved)
	}

	updated := llmDoc()
	updated["apply"] = true
	rec = send(t, s, "PUT", "/api/llm", map[string]any{"doc": updated, "revision": saved.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != 200 || saved.Backup == "" {
		t.Fatalf("mise à jour : %d %s", rec.Code, rec.Body.String())
	}
	backup, err := os.ReadFile(filepath.Join(path+".history", saved.Backup))
	if err != nil || string(backup) != string(data) {
		t.Fatalf("sauvegarde : %v %q", err, backup)
	}

	rec = send(t, s, "PUT", "/api/llm", map[string]any{"doc": llmDoc(), "revision": "stale"}, nil)
	if rec.Code != 409 {
		t.Fatalf("révision périmée : %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(path); string(got) != saved.YAML {
		t.Fatal("le conflit ne doit pas écraser le fichier")
	}
}

func TestLLMAPIValidationAndWriteProtection(t *testing.T) {
	s, path := newLLMAPIServer(t)
	bad := map[string]any{
		"version": 1,
		"enabled": true,
		"url":     "https://llm.example.org/chat/completions",
		"models":  []any{},
		"categories": []any{
			map[string]any{"name": "bad name", "folder": "Review"},
		},
	}
	rec := send(t, s, "POST", "/api/llm/validate", map[string]any{"doc": bad}, nil)
	var validation llmValidateResponse
	decode(t, rec, &validation)
	if rec.Code != 200 || validation.OK || len(validation.Issues) == 0 {
		t.Fatalf("configuration invalide : %d %+v", rec.Code, validation)
	}
	rec = send(t, s, "PUT", "/api/llm", map[string]any{"doc": bad, "revision": "absent"}, nil)
	if rec.Code != 422 {
		t.Fatalf("écriture invalide : %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("la configuration invalide ne doit pas être écrite : %v", err)
	}

	rec = send(t, s, "POST", "/api/llm/validate", map[string]any{"doc": llmDoc()},
		func(r *http.Request) { r.Header.Del(writeHeaderName) })
	if rec.Code != 403 {
		t.Fatalf("validation sans en-tête anti-CSRF : %d", rec.Code)
	}
}

func TestLLMAPIDoesNotReturnUnknownSecretFields(t *testing.T) {
	s, path := newLLMAPIServer(t)
	raw := []byte("version: 1\nenabled: false\napi_key: top-secret\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := send(t, s, "GET", "/api/llm", nil, nil)
	if strings.Contains(rec.Body.String(), "top-secret") {
		t.Fatal("une clé inconnue du YAML ne doit pas être renvoyée par l'API")
	}
	var state llmState
	decode(t, rec, &state)
	if rec.Code != 200 || len(state.Issues) != 1 || state.Doc == nil || state.YAML != "" {
		t.Fatalf("configuration invalide : %d %+v", rec.Code, state)
	}
}
