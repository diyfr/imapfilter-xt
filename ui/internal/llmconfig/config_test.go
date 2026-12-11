package llmconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validConfig() map[string]any {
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

func TestValidateDisabledAndEnabledConfigs(t *testing.T) {
	if issues := Validate(Empty()); len(issues) != 0 {
		t.Fatalf("configuration désactivée : %v", issues)
	}
	disabled := Empty()
	disabled["url"] = ""
	if issues := Validate(disabled); len(issues) != 0 {
		t.Fatalf("configuration désactivée sans endpoint : %v", issues)
	}
	if issues := Validate(validConfig()); len(issues) != 0 {
		t.Fatalf("configuration active : %v", issues)
	}
}

func TestExampleConfiguration(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "llm.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if issues := Validate(doc); len(issues) != 0 {
		t.Fatalf("exemple invalide : %v", issues)
	}
	if !HasYAMLComments(data) {
		t.Fatal("les commentaires de l'exemple ne sont pas détectés")
	}
}

func TestValidateRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name string
		edit func(map[string]any)
		path string
	}{
		{"url manquante", func(doc map[string]any) { delete(doc, "url") }, "url"},
		{"modèle manquant", func(doc map[string]any) { doc["models"] = []any{} }, "models"},
		{"catégorie dupliquée", func(doc map[string]any) {
			doc["categories"] = []any{
				map[string]any{"name": "same", "folder": "A"},
				map[string]any{"name": "same", "folder": "B"},
			}
		}, "categories[2].name"},
		{"variable api invalide", func(doc map[string]any) { doc["api_key_env"] = "bad-name" }, "api_key_env"},
		{"température hors limite", func(doc map[string]any) { doc["temperature"] = 3.0 }, "temperature"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc := validConfig()
			test.edit(doc)
			issues := Validate(doc)
			for _, issue := range issues {
				if issue.Path == test.path {
					return
				}
			}
			t.Fatalf("chemin %q absent des problèmes : %+v", test.path, issues)
		})
	}
}

func TestParseEmitRoundTripQuotesYAML11Strings(t *testing.T) {
	doc := validConfig()
	doc["categories"] = []any{
		map[string]any{"name": "no", "folder": "2026-01-01", "description": "on"},
	}
	data, err := Emit(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`name: "no"`, `folder: "2026-01-01"`, `description: "on"`} {
		if !bytes.Contains(data, []byte(expected)) {
			t.Errorf("YAML sans valeur citée %q :\n%s", expected, data)
		}
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if issues := Validate(parsed); len(issues) != 0 {
		t.Fatalf("YAML émis invalide : %v", issues)
	}
}

func TestParseRejectsAliasesAndMultipleDocuments(t *testing.T) {
	for _, input := range []string{
		"version: 1\ncopy: &copy {enabled: false}\nother: *copy\n",
		"version: 1\nenabled: false\n---\nversion: 1\nenabled: false\n",
	} {
		if _, err := Parse([]byte(input)); err == nil || !strings.Contains(err.Error(), "YAML invalide") {
			t.Errorf("entrée acceptée ou erreur imprécise pour %q: %v", input, err)
		}
	}
}

func TestSanitizeDropsUnknownAndSecretShapedFields(t *testing.T) {
	doc := map[string]any{
		"version":     1,
		"api_key":     "must-not-be-returned",
		"api_key_env": "literal-secret",
		"categories":  []any{map[string]any{"name": "review", "folder": "Review", "secret": "hidden"}},
		"truncation":  map[string]any{"body": 100, "private": "hidden"},
		"unexpected":  "hidden",
	}
	safe := Sanitize(doc)
	if _, ok := safe["api_key"]; ok {
		t.Fatal("clé inconnue renvoyée")
	}
	if _, ok := safe["api_key_env"]; ok {
		t.Fatal("valeur api_key_env invalide renvoyée")
	}
	category := safe["categories"].([]any)[0].(map[string]any)
	if _, ok := category["secret"]; ok {
		t.Fatal("champ de catégorie inconnu renvoyé")
	}
	truncation := safe["truncation"].(map[string]any)
	if _, ok := truncation["private"]; ok {
		t.Fatal("champ truncation inconnu renvoyé")
	}
}

func TestHasYAMLCommentsDetectsInlineOnly(t *testing.T) {
	if !HasYAMLComments([]byte("url: https://example.org/api # note\n")) {
		t.Fatal("commentaire inline non détecté")
	}
	if HasYAMLComments([]byte(`url: "https://example.org/#fragment"`)) {
		t.Fatal("fragment d'URL pris pour un commentaire")
	}
}
