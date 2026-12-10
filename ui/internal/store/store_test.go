package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Copie du schéma créé par src/store.lua (le moteur reste la référence).
const fixtureSchema = `
PRAGMA journal_mode=WAL;
CREATE TABLE message_decisions(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT NOT NULL, mailbox TEXT NOT NULL, uidvalidity TEXT NOT NULL, uid INTEGER NOT NULL, message_id TEXT, decision_source TEXT NOT NULL, decision TEXT NOT NULL, rule_id TEXT, confidence REAL, rules_version TEXT NOT NULL, processed_at TEXT NOT NULL, action_type TEXT, action_folder TEXT, action_status TEXT NOT NULL DEFAULT 'not_required', action_message TEXT, from_addr TEXT, to_addr TEXT, subject TEXT, msg_date TEXT, reason TEXT, advisories TEXT, UNIQUE(account_id,mailbox,uidvalidity,uid));
CREATE TABLE processing_logs(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT, mailbox TEXT, uid INTEGER, level TEXT NOT NULL, event TEXT NOT NULL, details TEXT, created_at TEXT NOT NULL);
CREATE TABLE account_state(account_id TEXT PRIMARY KEY, failures INTEGER NOT NULL DEFAULT 0, next_retry_at INTEGER NOT NULL DEFAULT 0, last_success_at INTEGER, last_error TEXT);
CREATE TABLE undone_messages(account_id TEXT NOT NULL, message_id TEXT NOT NULL, undone_at TEXT NOT NULL, PRIMARY KEY(account_id,message_id));
CREATE TABLE llm_cache(config_hash TEXT NOT NULL, message_id TEXT NOT NULL, model TEXT, category TEXT NOT NULL, confidence REAL, reason TEXT, tokens_in INTEGER, tokens_out INTEGER, created_at TEXT NOT NULL, PRIMARY KEY(config_hash,message_id));
`

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s : %v", query, err)
	}
}

const insertDecision = `INSERT INTO message_decisions(account_id,mailbox,uidvalidity,uid,message_id,decision_source,decision,rule_id,confidence,rules_version,processed_at,action_type,action_folder,action_status,action_message,from_addr,to_addr,subject,reason,advisories)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

// newFixture crée une base type moteur, en WAL, puis l'ouvre via Store (lecture seule).
func newFixture(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mailfilter.sqlite3")
	rw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	rw.SetMaxOpenConns(1)
	mustExec(t, rw, fixtureSchema)

	d := func(acc string, uid int, msgID, src, dec, rule string, conf any, at, folder, status, msg, from, subject, reason, adv string) {
		mustExec(t, rw, insertDecision, acc, "INBOX", "42", uid, msgID, src, dec, rule, conf, "v1", at, dec, folder, status, msg,
			from, "me@example.org", subject, reason, adv)
	}
	d("padawan", 1, "<a@x>", "rule", "move", "invoice", nil, "2026-12-01T10:00:00Z", "Factures", "applied", "ok", "billing@shop.fr", "Facture de décembre", "", "")
	d("padawan", 2, "<b@x>", "rule", "move", "news", nil, "2026-12-02T10:00:00Z", "Newsletters", "failed", "Dossier cible inexistant", "news@site.org", "Votre lettre", "", "promo")
	d("padawan", 3, "<c@x>", "llm", "move", "llm:promotions", 0.91, "2026-12-03T10:00:00Z", "Promotions", "suggested", "", "deal@shop.fr", "-50% sur tout", "publicité évidente", "")
	d("padawan", 4, "<d@x>", "llm", "none", "", 0.2, "2026-12-04T10:00:00Z", "", "not_required", "", "friend@mail.fr", "Salut !", "confiance insuffisante", "")
	d("kid", 5, "<e@x>", "rules", "none", "", nil, "2026-12-05T10:00:00Z", "", "not_required", "", "x@y.z", "100% sûr_", "", "")
	d("kid", 6, "<a@x>", "rule", "move", "invoice", nil, "2026-12-06T10:00:00Z", "Factures", "pending", "Plafond", "=cmd|' /C calc'!A0", "Facture", "", "")

	mustExec(t, rw, `INSERT INTO processing_logs(account_id,mailbox,uid,level,event,details,created_at) VALUES
		('padawan','INBOX',2,'INFO','decision','decision=move','2026-12-02T10:00:00Z'),
		('padawan','INBOX',2,'WARN','action','status=failed','2026-12-02T10:00:01Z'),
		('padawan','INBOX',3,'INFO','decision','source=llm','2026-12-03T10:00:00Z'),
		('kid','INBOX',NULL,'ERROR','account_failed','connexion refusée','2026-12-06T09:00:00Z')`)
	mustExec(t, rw, `INSERT INTO llm_cache VALUES('h','<c@x>','gpt-mini','promotions',0.91,'publicité évidente',120,12,'2026-12-03T10:00:00Z')`)
	mustExec(t, rw, `INSERT INTO account_state VALUES('kid',2,1796000000,1795000000,'connexion refusée')`)
	mustExec(t, rw, `INSERT INTO undone_messages VALUES('padawan','<a@x>','2026-12-02T12:00:00Z')`)

	st := New(path)
	t.Cleanup(func() { st.Close() })
	return st, rw
}

func ids(page *DecisionPage) []int64 {
	var out []int64
	for _, d := range page.Items {
		out = append(out, d.UID)
	}
	return out
}

func equalInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDecisionsPaginationAndSort(t *testing.T) {
	st, _ := newFixture(t)
	ctx := context.Background()

	page, err := st.Decisions(ctx, DecisionFilter{}, Page{Page: 1, Size: 4, Sort: "processed_at", Desc: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 6 || page.Pages != 2 || !equalInts(ids(page), []int64{6, 5, 4, 3}) {
		t.Fatalf("page 1 inattendue : total=%d pages=%d uids=%v", page.Total, page.Pages, ids(page))
	}
	page, _ = st.Decisions(ctx, DecisionFilter{}, Page{Page: 2, Size: 4, Sort: "processed_at", Desc: true})
	if !equalInts(ids(page), []int64{2, 1}) {
		t.Fatalf("page 2 inattendue : %v", ids(page))
	}
	page, _ = st.Decisions(ctx, DecisionFilter{}, Page{Page: 9, Size: 4})
	if len(page.Items) != 0 || page.Total != 6 {
		t.Fatalf("page hors limites : %+v", page)
	}

	page, _ = st.Decisions(ctx, DecisionFilter{}, Page{Page: 1, Size: 3, Sort: "account", Desc: false})
	if page.Items[0].Account != "kid" {
		t.Fatalf("tri par compte : %v", page.Items[0].Account)
	}
	// Une colonne de tri inconnue ne doit jamais atteindre le SQL.
	if _, err := st.Decisions(ctx, DecisionFilter{}, Page{Sort: "uid; DROP TABLE message_decisions"}); err != nil {
		t.Fatalf("tri invalide : %v", err)
	}
	page, _ = st.Decisions(ctx, DecisionFilter{}, Page{Size: 1000})
	if page.Size != MaxPageSize {
		t.Fatalf("taille de page non bornée : %d", page.Size)
	}
}

func TestDecisionFilters(t *testing.T) {
	st, _ := newFixture(t)
	ctx := context.Background()
	half := 0.5
	cases := []struct {
		name string
		f    DecisionFilter
		want []int64
	}{
		{"compte", DecisionFilter{Accounts: []string{"kid"}}, []int64{6, 5}},
		{"statuts multiples", DecisionFilter{Statuses: []string{"failed", "pending"}}, []int64{6, 2}},
		{"origine LLM", DecisionFilter{Sources: []string{"llm"}}, []int64{4, 3}},
		{"règle", DecisionFilter{Rules: []string{"invoice"}}, []int64{6, 1}},
		{"dossier", DecisionFilter{Folders: []string{"Promotions"}}, []int64{3}},
		{"décision", DecisionFilter{Decisions: []string{"none"}}, []int64{5, 4}},
		{"recherche sujet", DecisionFilter{Q: "facture"}, []int64{6, 1}},
		{"recherche expéditeur", DecisionFilter{Q: "shop.fr"}, []int64{3, 1}},
		{"recherche raison", DecisionFilter{Q: "publicité"}, []int64{3}},
		{"recherche Message-ID", DecisionFilter{Q: "<d@x>"}, []int64{4}},
		{"pourcentage littéral", DecisionFilter{Q: "100%"}, []int64{5}},
		{"underscore littéral", DecisionFilter{Q: "sûr_"}, []int64{5}},
		{"période", DecisionFilter{Since: "2026-12-02T00:00:00Z", Until: "2026-12-04T00:00:00Z"}, []int64{3, 2}},
		{"confiance min", DecisionFilter{MinConf: &half}, []int64{3}},
		{"confiance max", DecisionFilter{MaxConf: &half}, []int64{4}},
		{"avec raison", DecisionFilter{WithReason: true}, []int64{4, 3}},
		{"combinaison", DecisionFilter{Accounts: []string{"padawan"}, Q: "facture", Statuses: []string{"applied"}}, []int64{1}},
		{"injection SQL", DecisionFilter{Q: "'; DROP TABLE message_decisions; --"}, nil},
		{"aucune valeur", DecisionFilter{Accounts: []string{"inconnu"}}, nil},
	}
	for _, c := range cases {
		page, err := st.Decisions(ctx, c.f, Page{Sort: "processed_at", Desc: true})
		if err != nil {
			t.Fatalf("%s : %v", c.name, err)
		}
		if !equalInts(ids(page), c.want) {
			t.Errorf("%s : attendu %v, reçu %v", c.name, c.want, ids(page))
		}
	}
	// La table doit toujours exister après la tentative d'injection.
	if page, err := st.Decisions(ctx, DecisionFilter{}, Page{}); err != nil || page.Total != 6 {
		t.Fatalf("table altérée : %v %v", page, err)
	}
}

func TestDecisionFieldsAndContext(t *testing.T) {
	st, _ := newFixture(t)
	page, _ := st.Decisions(context.Background(), DecisionFilter{Rules: []string{"news"}}, Page{})
	d := page.Items[0]
	if d.Subject != "Votre lettre" || d.From != "news@site.org" || d.Status != "failed" || d.Folder != "Newsletters" ||
		len(d.Advisories) != 1 || d.Advisories[0] != "promo" || d.Confidence != nil {
		t.Fatalf("décision mal lue : %+v", d)
	}
	page, _ = st.Decisions(context.Background(), DecisionFilter{Rules: []string{"llm:promotions"}}, Page{})
	if c := page.Items[0].Confidence; c == nil || *c != 0.91 {
		t.Fatalf("confiance : %v", c)
	}
}

func TestDecisionDetail(t *testing.T) {
	st, _ := newFixture(t)
	ctx := context.Background()

	page, _ := st.Decisions(ctx, DecisionFilter{Rules: []string{"news"}}, Page{})
	detail, err := st.Decision(ctx, page.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Logs) != 2 || detail.Logs[1].Level != "WARN" {
		t.Fatalf("journal du message : %+v", detail.Logs)
	}

	page, _ = st.Decisions(ctx, DecisionFilter{Rules: []string{"llm:promotions"}}, Page{})
	detail, _ = st.Decision(ctx, page.Items[0].ID)
	if len(detail.LLM) != 1 || detail.LLM[0].Model != "gpt-mini" || detail.LLM[0].TokensIn != 120 {
		t.Fatalf("LLM : %+v", detail.LLM)
	}

	// Même Message-ID traité deux fois (comptes différents) : l'historique reste cantonné au compte.
	page, _ = st.Decisions(ctx, DecisionFilter{Accounts: []string{"padawan"}, Rules: []string{"invoice"}}, Page{})
	detail, _ = st.Decision(ctx, page.Items[0].ID)
	if detail.UndoneAt == "" || len(detail.History) != 0 {
		t.Fatalf("annulation / historique : %q %v", detail.UndoneAt, detail.History)
	}

	if _, err := st.Decision(ctx, 9999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("décision inconnue : %v", err)
	}
}

func TestLogsFacetsSummary(t *testing.T) {
	st, _ := newFixture(t)
	ctx := context.Background()

	logs, err := st.Logs(ctx, LogFilter{Levels: []string{"WARN", "ERROR"}}, Page{Desc: true})
	if err != nil || logs.Total != 2 || logs.Items[0].Level != "ERROR" || logs.Items[0].UID != nil {
		t.Fatalf("journal filtré : %+v %v", logs, err)
	}
	uid := int64(2)
	logs, _ = st.Logs(ctx, LogFilter{UID: &uid, Q: "failed"}, Page{})
	if logs.Total != 1 {
		t.Fatalf("journal par uid : %+v", logs)
	}
	logs, _ = st.Logs(ctx, LogFilter{Q: "%"}, Page{})
	if logs.Total != 0 {
		t.Fatalf("joker non échappé : %d", logs.Total)
	}

	f, err := st.Facets(ctx)
	if err != nil || len(f.Accounts) != 2 || len(f.Statuses) != 5 || len(f.Levels) != 3 {
		t.Fatalf("facettes : %+v %v", f, err)
	}

	sum, err := st.Summary(ctx, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Total != 6 || len(sum.Days) != 6 || sum.Statuses[0].Key != "not_required" || sum.Statuses[0].Count != 2 {
		t.Fatalf("synthèse : %+v", sum)
	}
	if len(sum.State) != 1 || sum.State[0].Failures != 2 || sum.State[0].NextRetryAt == "" {
		t.Fatalf("état des comptes : %+v", sum.State)
	}
	if len(sum.LLM) != 1 || sum.LLM[0].TokensOut != 12 {
		t.Fatalf("usage LLM : %+v", sum.LLM)
	}
	later, _ := st.Summary(ctx, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if later.Total != 2 {
		t.Fatalf("période : %d", later.Total)
	}
}

func TestCSVExport(t *testing.T) {
	st, _ := newFixture(t)
	var buf bytes.Buffer
	if err := st.WriteDecisionsCSV(context.Background(), DecisionFilter{}, Page{Sort: "processed_at", Desc: true}, 3, &buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("1 en-tête + 3 lignes attendues (plafond), reçu %d :\n%s", len(lines), buf.String())
	}
	if !strings.Contains(buf.String(), "'=cmd") {
		t.Fatalf("formule de tableur non neutralisée :\n%s", buf.String())
	}
}

func TestReadOnlyAndUnavailable(t *testing.T) {
	st, _ := newFixture(t)
	db, _, err := st.conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM message_decisions"); err == nil {
		t.Fatal("la connexion doit être en lecture seule")
	}

	missing := New(filepath.Join(t.TempDir(), "absent.sqlite3"))
	if _, err := missing.Decisions(context.Background(), DecisionFilter{}, Page{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("base absente : %v", err)
	}
}

// Un moteur plus ancien que l'interface n'a pas encore les colonnes de contexte.
func TestLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.sqlite3")
	rw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	mustExec(t, rw, `CREATE TABLE message_decisions(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT NOT NULL, mailbox TEXT NOT NULL, uidvalidity TEXT NOT NULL, uid INTEGER NOT NULL, message_id TEXT, decision_source TEXT NOT NULL, decision TEXT NOT NULL, rule_id TEXT, confidence REAL, rules_version TEXT NOT NULL, processed_at TEXT NOT NULL, action_type TEXT, action_folder TEXT, action_status TEXT NOT NULL DEFAULT 'not_required', action_message TEXT)`)
	mustExec(t, rw, `INSERT INTO message_decisions(account_id,mailbox,uidvalidity,uid,decision_source,decision,rules_version,processed_at) VALUES('a','INBOX','1',1,'rules','none','v','2026-12-01T00:00:00Z')`)

	st := New(path)
	defer st.Close()
	page, err := st.Decisions(context.Background(), DecisionFilter{Q: "x"}, Page{Sort: "subject"})
	if err != nil || page.Total != 0 {
		t.Fatalf("schéma ancien : %+v %v", page, err)
	}
	page, err = st.Decisions(context.Background(), DecisionFilter{}, Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Subject != "" {
		t.Fatalf("schéma ancien : %+v %v", page, err)
	}
	if _, err := st.Logs(context.Background(), LogFilter{}, Page{}); err != nil {
		t.Fatalf("journal absent : %v", err)
	}
	if _, err := st.Summary(context.Background(), time.Now().AddDate(0, 0, -400)); err != nil {
		t.Fatalf("synthèse sans tables annexes : %v", err)
	}
}
