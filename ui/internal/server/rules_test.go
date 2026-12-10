package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"imapfilter-xt/ui/internal/rules"
	"imapfilter-xt/ui/internal/store"
)

func newRulesServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.yaml")
	u, _ := url.Parse("https://mail.example.org")
	st := store.New(filepath.Join(dir, "absent.sqlite3"))
	t.Cleanup(func() { st.Close() })
	s := New(Config{PublicURL: u, Login: testLogin, Password: testPassword, RulesPath: path}, st, testStatic())
	clock := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s.rules.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	return s, path
}

func send(t *testing.T, s *Server, method, target string, body any, mod func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	req.RemoteAddr = "192.0.2.10:4000"
	req.SetBasicAuth(testLogin, testPassword)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(writeHeaderName, writeHeaderVal)
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func rule(id, folder string) map[string]any {
	return map[string]any{
		"id": id, "comment": "note " + id,
		"match":  map[string]any{"from": []any{id + "@example.org"}, "subject_contains": "facture"},
		"action": map[string]any{"type": "move", "folder": folder},
	}
}

func docOf(rs ...map[string]any) map[string]any {
	list := []any{}
	for _, r := range rs {
		list = append(list, r)
	}
	return map[string]any{"version": 1, "rules": list}
}

func getState(t *testing.T, s *Server) rulesState {
	t.Helper()
	rec := send(t, s, "GET", "/api/rules", nil, nil)
	var st rulesState
	decode(t, rec, &st)
	if rec.Code != 200 {
		t.Fatalf("GET /api/rules : %d %s", rec.Code, rec.Body.String())
	}
	return st
}

func TestRulesDisabledAndMissingFile(t *testing.T) {
	s, _ := newTestServer(t, true)
	rec := send(t, s, "GET", "/api/rules", nil, nil)
	var st rulesState
	decode(t, rec, &st)
	if rec.Code != 200 || st.Available || st.Reason == "" {
		t.Fatalf("éditeur désactivé : %d %+v", rec.Code, st)
	}
	if rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(), "revision": "absent"}, nil); rec.Code != 404 {
		t.Fatalf("écriture désactivée : %d", rec.Code)
	}

	s, _ = newRulesServer(t)
	st = getState(t, s)
	if !st.Available || st.Exists || st.Revision != "absent" || !st.Writable || len(st.Issues) != 0 {
		t.Fatalf("fichier absent : %+v", st)
	}
	if issues := rules.Validate(rules.Normalize(st.Doc)); len(issues) != 0 {
		t.Fatalf("document vierge invalide : %v", issues)
	}

	s.rules.path = filepath.Join(t.TempDir(), "missing-dir", "rules.yaml")
	if st := getState(t, s); st.Available || !strings.Contains(st.Reason, "introuvable") {
		t.Fatalf("dossier absent : %+v", st)
	}
}

func TestSaveRulesLifecycle(t *testing.T) {
	s, path := newRulesServer(t)

	// Première écriture : fichier absent, aucune sauvegarde à faire.
	rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "Factures")), "revision": "absent"}, nil)
	var saved saveResponse
	decode(t, rec, &saved)
	if rec.Code != 200 || saved.Backup != "" || saved.Unchanged {
		t.Fatalf("première écriture : %d %s", rec.Code, rec.Body.String())
	}
	data, _ := os.ReadFile(path)
	if saved.Revision != rules.Revision(data) || !strings.Contains(string(data), "comment: note a") {
		t.Fatalf("contenu écrit : %q", data)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("fichiers résiduels : %v", entries)
	}

	st := getState(t, s)
	if !st.Exists || st.Revision != saved.Revision || len(st.Issues) != 0 || st.YAML != string(data) {
		t.Fatalf("relecture : %+v", st)
	}

	// Enregistrer le même contenu ne crée ni sauvegarde ni écriture.
	rec = send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "Factures")), "revision": st.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != 200 || !saved.Unchanged || saved.Backup != "" {
		t.Fatalf("contenu identique : %d %+v", rec.Code, saved)
	}

	// Modification : l'ancienne version est sauvegardée.
	rec = send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "Factures"), rule("b", "Promos")), "revision": st.Revision}, nil)
	decode(t, rec, &saved)
	if rec.Code != 200 || saved.Backup == "" {
		t.Fatalf("modification : %d %s", rec.Code, rec.Body.String())
	}
	backup, err := os.ReadFile(filepath.Join(path+".history", saved.Backup))
	if err != nil || string(backup) != string(data) {
		t.Fatalf("sauvegarde : %v %q", err, backup)
	}

	var hist struct{ Items []historyItem }
	decode(t, send(t, s, "GET", "/api/rules/history", nil, nil), &hist)
	if len(hist.Items) != 1 || hist.Items[0].Name != saved.Backup {
		t.Fatalf("historique : %+v", hist)
	}
	var old rulesState
	rec = send(t, s, "GET", "/api/rules/history/"+saved.Backup, nil, nil)
	decode(t, rec, &old)
	if rec.Code != 200 || len(old.Doc.(map[string]any)["rules"].([]any)) != 1 {
		t.Fatalf("version ancienne : %d %+v", rec.Code, old)
	}
}

func TestSaveRulesRejections(t *testing.T) {
	s, path := newRulesServer(t)
	good := map[string]any{"doc": docOf(rule("a", "F")), "revision": "absent"}

	cases := []struct {
		name string
		body any
		mod  func(*http.Request)
		code int
	}{
		{"sans en-tête anti-CSRF", good, func(r *http.Request) { r.Header.Del(writeHeaderName) }, 403},
		{"mauvais type de contenu", good, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"champ inconnu", map[string]any{"doc": docOf(), "revision": "absent", "extra": 1}, nil, 400},
		{"origine étrangère", good, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		{"règles invalides", map[string]any{"doc": docOf(map[string]any{"id": "x"}), "revision": "absent"}, nil, 422},
		{"match vide", map[string]any{"doc": docOf(map[string]any{"id": "x", "match": map[string]any{}, "action": map[string]any{"type": "none"}}), "revision": "absent"}, nil, 422},
		{"révision périmée", map[string]any{"doc": docOf(rule("a", "F")), "revision": "deadbeef"}, nil, 409},
	}
	for _, c := range cases {
		if rec := send(t, s, "PUT", "/api/rules", c.body, c.mod); rec.Code != c.code {
			t.Errorf("%s : %d au lieu de %d (%s)", c.name, rec.Code, c.code, rec.Body.String())
		}
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("aucun refus ne doit écrire le fichier")
	}

	rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(map[string]any{"id": "x"}), "revision": "absent"}, nil)
	var body struct {
		Issues []rules.Issue `json:"issues"`
	}
	decode(t, rec, &body)
	if len(body.Issues) == 0 || body.Issues[0].Path != "rules[1].match" {
		t.Fatalf("problèmes retournés : %+v", body)
	}

	req := httptest.NewRequest("PUT", "/api/rules", strings.NewReader(`{"doc":[[[[}`))
	req.SetBasicAuth(testLogin, testPassword)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(writeHeaderName, writeHeaderVal)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("JSON invalide : %d", rec.Code)
	}
	huge := strings.Repeat("a", maxBodySize+10)
	rec = send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(), "revision": huge}, nil)
	if rec.Code != 413 {
		t.Fatalf("corps trop volumineux : %d", rec.Code)
	}
}

func TestSaveRulesConflictAndExternalEdit(t *testing.T) {
	s, path := newRulesServer(t)
	send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "F")), "revision": "absent"}, nil)
	st := getState(t, s)

	// Modification faite hors de l'interface entre le chargement et l'enregistrement.
	external := []byte("version: 1\nrules: []\n")
	os.WriteFile(path, external, 0o644)
	rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "G")), "revision": st.Revision}, nil)
	if rec.Code != 409 {
		t.Fatalf("conflit : %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(path); string(got) != string(external) {
		t.Fatal("le fichier modifié ailleurs ne doit pas être écrasé")
	}
	var conflict struct {
		Current string `json:"current_revision"`
	}
	decode(t, rec, &conflict)
	if conflict.Current != rules.Revision(external) {
		t.Fatalf("révision courante : %q", conflict.Current)
	}
}

func TestBackupsArePruned(t *testing.T) {
	s, path := newRulesServer(t)
	rev := "absent"
	for i := 0; i < keepBackups+6; i++ {
		rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule(fmt.Sprintf("r%d", i), "F")), "revision": rev}, nil)
		var saved saveResponse
		decode(t, rec, &saved)
		if rec.Code != 200 {
			t.Fatalf("écriture %d : %d %s", i, rec.Code, rec.Body.String())
		}
		rev = saved.Revision
	}
	entries, _ := os.ReadDir(path + ".history")
	if len(entries) != keepBackups {
		t.Fatalf("%d sauvegardes conservées au lieu de %d", len(entries), keepBackups)
	}
}

func TestSavePreservesFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("les permissions POSIX n'existent pas sous Windows")
	}
	s, path := newRulesServer(t)
	os.WriteFile(path, []byte("version: 1\nrules: []\n"), 0o640)
	st := getState(t, s)
	send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "F")), "revision": st.Revision}, nil)
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Fatalf("permissions : %v", info.Mode())
	}
}

func TestGetRulesBrokenFiles(t *testing.T) {
	s, path := newRulesServer(t)

	os.WriteFile(path, []byte("rules: [unclosed"), 0o644)
	st := getState(t, s)
	if st.ParseError == "" || st.Doc != nil || st.YAML == "" || st.Revision == "" {
		t.Fatalf("YAML cassé : %+v", st)
	}

	os.WriteFile(path, []byte("# note\nversion: 1\nrules:\n  - id: a\n    match: {bogus: 1}\n    action: {type: none}\n"), 0o644)
	st = getState(t, s)
	if st.ParseError != "" || len(st.Issues) != 1 || st.Issues[0].Path != "rules[1].match" || !st.HasYAMLComments {
		t.Fatalf("règles invalides : %+v", st)
	}
	// Un fichier cassé peut être remplacé, à condition d'en connaître la révision.
	rec := send(t, s, "PUT", "/api/rules", map[string]any{"doc": docOf(rule("a", "F")), "revision": st.Revision}, nil)
	if rec.Code != 200 {
		t.Fatalf("remplacement : %d %s", rec.Code, rec.Body.String())
	}
}

func TestValidateEndpoint(t *testing.T) {
	s, _ := newRulesServer(t)

	var resp validateResponse
	decode(t, send(t, s, "POST", "/api/rules/validate", map[string]any{"doc": docOf(rule("a", "F"))}, nil), &resp)
	if !resp.OK || !strings.Contains(resp.YAML, "id: a") || len(resp.Issues) != 0 {
		t.Fatalf("document valide : %+v", resp)
	}

	bad := docOf(rule("a", "F"), rule("a", "G"))
	decode(t, send(t, s, "POST", "/api/rules/validate", map[string]any{"doc": bad}, nil), &resp)
	resp = validateResponse{}
	decode(t, send(t, s, "POST", "/api/rules/validate", map[string]any{"doc": bad}, nil), &resp)
	if resp.OK || len(resp.Issues) != 1 || resp.Issues[0].Path != "rules[2].id" || resp.YAML != "" {
		t.Fatalf("identifiant dupliqué : %+v", resp)
	}

	if rec := send(t, s, "POST", "/api/rules/validate", map[string]any{"doc": bad}, func(r *http.Request) { r.Header.Del(writeHeaderName) }); rec.Code != 403 {
		t.Fatalf("validation sans en-tête : %d", rec.Code)
	}
}

func TestValidateWarnsUnknownAccounts(t *testing.T) {
	// base de données avec le compte « a » : une règle visant « ghost » est signalée.
	s, _ := newTestServer(t, true)
	s.rules = newRulesFile(filepath.Join(t.TempDir(), "rules.yaml"))
	r := rule("x", "F")
	r["accounts"] = []any{"a", "ghost"}
	var resp validateResponse
	decode(t, send(t, s, "POST", "/api/rules/validate", map[string]any{"doc": docOf(r)}, nil), &resp)
	if !resp.OK || len(resp.Warnings) != 1 || resp.Warnings[0].Path != "rules[1].accounts[2]" {
		t.Fatalf("avertissements : %+v", resp)
	}
}

func TestHistoryRejectsTraversal(t *testing.T) {
	s, path := newRulesServer(t)
	os.WriteFile(filepath.Join(filepath.Dir(path), "secret.yaml"), []byte("x: 1"), 0o600)
	for _, name := range []string{"..%2Fsecret.yaml", "secret.yaml", "rules-20261210T080000Z-zzzzzzzz.yaml", "..%2F..%2Fetc%2Fpasswd"} {
		if rec := send(t, s, "GET", "/api/rules/history/"+name, nil, nil); rec.Code != 404 && rec.Code != 400 {
			t.Errorf("%s : %d", name, rec.Code)
		}
	}
	if rec := send(t, s, "GET", "/api/rules/history/rules-20261210T080000Z-abcdef01.yaml", nil, nil); rec.Code != 404 {
		t.Fatalf("version absente : %d", rec.Code)
	}
}
