package accountsconfig

import (
	"fmt"
	"strings"
	"testing"
)

func validDocument() map[string]any {
	return map[string]any{
		"version": int64(1),
		"accounts": []any{
			map[string]any{
				"id":         "personal",
				"server":     "imap.example.org",
				"username":   "no",
				"ssl":        true,
				"mailbox":    "INBOX",
				"secret_env": "MAILFILTER_IMAP_PERSONAL",
			},
		},
	}
}

func TestParseAndEmitExample(t *testing.T) {
	raw := []byte(`version: 1
accounts:
  - id: padawan
    server: imap.exemple.fr
    username: padawan@exemple.fr
    ssl: true
    mailbox: INBOX
    expunge: false
    # secret is only referenced by name
    secret_env: MAILFILTER_IMAP_PADAWAN
`)
	doc, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if issues := Validate(doc); len(issues) != 0 {
		t.Fatalf("configuration exemple invalide : %+v", issues)
	}
	serialized, err := Emit(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serialized), `username: "padawan@exemple.fr"`) {
		t.Fatalf("chaîne non citée dans le YAML : %s", serialized)
	}
	if !strings.Contains(string(serialized), "expunge: false") {
		t.Fatalf("option expunge absente du YAML sérialisé : %s", serialized)
	}
	if warnings := Warnings(doc); len(warnings) != 1 || warnings[0].Path != "accounts[1].expunge" {
		t.Fatalf("avertissement expunge attendu, obtenu %+v", warnings)
	}
	if !HasYAMLComments(raw) || HasYAMLComments([]byte("username: \"tag#value\"\n")) {
		t.Fatal("détection des commentaires YAML incorrecte")
	}
}

func TestValidateRequiresBooleanExpunge(t *testing.T) {
	doc := validDocument()
	account := doc["accounts"].([]any)[0].(map[string]any)
	account["expunge"] = "false"
	issues := Validate(doc)
	for _, issue := range issues {
		if issue.Path == "accounts[1].expunge" {
			return
		}
	}
	t.Fatalf("expunge non booléen accepté : %+v", issues)
}

func TestValidateRejectsMalformedAccounts(t *testing.T) {
	doc := validDocument()
	accounts := doc["accounts"].([]any)
	account := accounts[0].(map[string]any)
	account["secret_env"] = "not-a-valid-name"
	account["port"] = 70000
	account["uidvalidity"] = "0"
	account["unknown"] = true
	accounts = append(accounts, map[string]any{
		"id":     "personal",
		"server": "bad host",
	})
	doc["accounts"] = accounts
	if issues := Validate(doc); len(issues) < 5 {
		t.Fatalf("erreurs attendues pour champs invalides et identifiant dupliqué, obtenu %+v", issues)
	}
}

func TestSanitizeDropsUnknownAndStructuredValues(t *testing.T) {
	raw := map[string]any{
		"version":  int64(1),
		"password": "top-secret",
		"accounts": []any{
			map[string]any{
				"id":         "personal",
				"username":   map[string]any{"password": "nested-secret"},
				"secret_env": "MAILFILTER_IMAP_PERSONAL",
				"password":   "top-secret",
			},
		},
	}
	safe := Sanitize(raw)
	if text := fmt.Sprint(safe); strings.Contains(text, "top-secret") || strings.Contains(text, "nested-secret") {
		t.Fatalf("les réponses expurgées contiennent un secret : %s", text)
	}
	account := safe["accounts"].([]any)[0].(map[string]any)
	if _, ok := account["username"]; ok {
		t.Fatal("la valeur structurée ne doit pas être renvoyée comme nom d'utilisateur")
	}
	if _, ok := account["password"]; ok {
		t.Fatal("un champ secret inconnu ne doit pas être renvoyé")
	}
	if _, ok := safe["password"]; ok {
		t.Fatal("un champ secret racine inconnu ne doit pas être renvoyé")
	}
}

func TestParseRejectsDuplicateKeysAndMultipleDocuments(t *testing.T) {
	for _, raw := range []string{
		"version: 1\nversion: 1\naccounts: []\n",
		"version: 1\naccounts: []\n---\nversion: 1\naccounts: []\n",
	} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("YAML invalide accepté : %q", raw)
		}
	}
}
