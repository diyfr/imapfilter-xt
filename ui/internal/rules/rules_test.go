package rules

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type corpus struct {
	Cases []struct {
		Name  string `json:"name"`
		Valid bool   `json:"valid"`
		Path  string `json:"path"`
		Doc   any    `json:"doc"`
	} `json:"cases"`
}

func loadCorpus(t *testing.T) corpus {
	t.Helper()
	raw, err := os.ReadFile("../../../tests/rules_conformance.json")
	if err != nil {
		t.Fatalf("corpus de conformité introuvable : %v", err)
	}
	var c corpus
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Cases) < 40 {
		t.Fatalf("corpus trop petit : %d cas", len(c.Cases))
	}
	return c
}

// Même corpus que tests/rules_conformance.lua : validité et chemin de la première erreur.
func TestConformanceCorpus(t *testing.T) {
	for _, c := range loadCorpus(t).Cases {
		issues := Validate(Normalize(c.Doc))
		if (len(issues) == 0) != c.Valid {
			t.Errorf("%s : validité attendue %v, reçu %v", c.Name, c.Valid, issues)
			continue
		}
		if !c.Valid && issues[0].Path != c.Path {
			t.Errorf("%s : chemin attendu %q, reçu %q (%s)", c.Name, c.Path, issues[0].Path, issues[0].Message)
		}
	}
}

// Les documents valides du corpus doivent survivre à l'écriture puis à la relecture.
func TestEmitRoundTripCorpus(t *testing.T) {
	for _, c := range loadCorpus(t).Cases {
		if !c.Valid {
			continue
		}
		doc := Normalize(c.Doc)
		data, err := Emit(doc)
		if err != nil {
			t.Fatalf("%s : %v", c.Name, err)
		}
		if err := RoundTrips(data); err != nil {
			t.Errorf("%s : %v\n%s", c.Name, err, data)
		}
	}
}

func TestEmitFormat(t *testing.T) {
	doc := Normalize(map[string]any{"version": 1, "rules": []any{
		map[string]any{
			"action":   map[string]any{"folder": "Factures", "type": "move"},
			"match":    map[string]any{"subject_contains": "facture", "from": []any{"factures@fournisseur.fr"}},
			"priority": 100,
			"id":       "trusted_invoice",
			"comment":  "Factures du fournisseur: à classer",
			"accounts": []any{"padawan"},
		},
	}})
	if issues := Validate(doc); len(issues) > 0 {
		t.Fatal(issues)
	}
	data, err := Emit(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := `version: 1
rules:
  - id: trusted_invoice
    comment: "Factures du fournisseur: à classer"
    priority: 100
    accounts: [padawan]
    match:
      from: [factures@fournisseur.fr]
      subject_contains: [facture]
    action:
      type: move
      folder: Factures
`
	if string(data) != want {
		t.Fatalf("format inattendu :\n%s\nattendu :\n%s", data, want)
	}
}

func TestEmitEmptyAndQuoting(t *testing.T) {
	data, err := Emit(Empty())
	if err != nil || string(data) != "version: 1\nrules: []\n" {
		t.Fatalf("document vide : %q %v", data, err)
	}

	tricky := []any{"no", "Yes", "123", "2026-01-01", "a: b", "# x", " lead", "trail ", "é accentué", "multi\nligne", "'q'", `"d"`, "~", "null", "x #y", "100%", "{a}", "- a", "*", "&a", "!tag", "@at", "tab\there"}
	doc := Normalize(map[string]any{"version": 1, "rules": []any{map[string]any{
		"id": "t", "comment": "c", "match": map[string]any{"subject_contains": tricky, "headers": map[string]any{"X-A": tricky}},
		"action": map[string]any{"type": "none"},
	}}})
	if issues := Validate(doc); len(issues) > 0 {
		t.Fatal(issues)
	}
	data, err = Emit(doc)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(data)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	got := back.(map[string]any)["rules"].([]any)[0].(map[string]any)["match"].(map[string]any)["subject_contains"].([]any)
	if len(got) != len(tricky) {
		t.Fatalf("longueur : %d\n%s", len(got), data)
	}
	for i := range tricky {
		if got[i] != tricky[i] {
			t.Errorf("valeur %q relue %q", tricky[i], got[i])
		}
	}
	// Les chaînes ambiguës pour YAML 1.1 (lu par le moteur) doivent être entre guillemets.
	for _, ambiguous := range []string{`"no"`, `"Yes"`, `"123"`, `"2026-01-01"`, `"null"`} {
		if !strings.Contains(string(data), ambiguous) {
			t.Errorf("%s devrait être entre guillemets :\n%s", ambiguous, data)
		}
	}
}

func TestParse(t *testing.T) {
	doc, err := Parse([]byte(" \n"))
	if err != nil || len(Validate(doc)) != 0 {
		t.Fatalf("fichier vide : %v %v", doc, err)
	}
	if _, err := Parse([]byte("rules: [unclosed")); err == nil {
		t.Fatal("YAML invalide accepté")
	}
	if _, err := Parse([]byte("1: a\n")); err == nil {
		t.Fatal("clé non textuelle acceptée")
	}
	if _, err := Parse([]byte("a: 1\na: 2\n")); err == nil {
		t.Fatal("clé dupliquée acceptée")
	}
	doc, err = Parse([]byte("# un commentaire\nversion: 1\nrules:\n  - id: a\n    priority: 5\n    match: {from: a@b.fr}\n    action: {type: none}\n"))
	if err != nil || len(Validate(doc)) != 0 {
		t.Fatalf("document valide : %v %v", doc, err)
	}
	if !HasYAMLComments([]byte("x: 1\n  # note\n")) || HasYAMLComments([]byte("x: '#1'\n")) {
		t.Fatal("détection des commentaires")
	}
}

func TestValidateReportsAllIssuesAndLimits(t *testing.T) {
	doc := map[string]any{"version": int64(1), "rules": []any{
		map[string]any{"id": "a b", "match": map[string]any{}, "action": map[string]any{"type": "move"}},
	}}
	issues := Validate(doc)
	paths := []string{}
	for _, i := range issues {
		paths = append(paths, i.Path)
	}
	if got := strings.Join(paths, ","); got != "rules[1].id,rules[1].match,rules[1].action.folder" {
		t.Fatalf("problèmes : %s", got)
	}

	deep := map[string]any{"from": "a"}
	for i := 0; i < MaxDepth+2; i++ {
		deep = map[string]any{"not": deep}
	}
	issues = Validate(map[string]any{"version": int64(1), "rules": []any{
		map[string]any{"id": "d", "match": deep, "action": map[string]any{"type": "none"}}}})
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "profondément") {
		t.Fatalf("profondeur : %v", issues)
	}
}

func TestWarnings(t *testing.T) {
	doc := Normalize(map[string]any{"version": 1, "rules": []any{
		map[string]any{"id": "a", "accounts": []any{"padawan", "ghost"}, "mode": "advisory", "match": map[string]any{"from": "x"}, "action": map[string]any{"type": "move", "folder": "F"}},
	}})
	w := Warnings(doc, []string{"padawan"})
	if len(w) != 2 || w[0].Path != "rules[1].accounts[2]" || w[1].Path != "rules[1].action" {
		t.Fatalf("avertissements : %v", w)
	}
	if len(Warnings(doc, nil)) != 1 {
		t.Fatal("sans comptes connus, seul l'avertissement indicatif subsiste")
	}
}
