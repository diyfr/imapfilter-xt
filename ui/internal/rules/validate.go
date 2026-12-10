// Package rules valide, lit et écrit le fichier de règles YAML du moteur.
//
// La validation est volontairement alignée sur src/rules.lua : les deux implémentations sont comparées par
// tests/rules_conformance.json. Toute modification des règles de validité doit être faite des deux côtés.
package rules

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// Issue décrit un problème de validité, localisé par un chemin du type rules[2].match.all[1].
type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (i Issue) String() string { return i.Path + " " + i.Message }

// Limites propres à l'interface (plus strictes que le moteur) : elles protègent le serveur et l'éditeur.
const (
	MaxRules     = 500
	MaxDepth     = 8
	MaxListItems = 200
	MaxTextLen   = 500
	MaxComment   = 2000
)

var (
	idPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	ruleKeys   = set("id", "comment", "enabled", "priority", "mode", "accounts", "match", "action")
	matchKeys  = set("from", "from_domain", "to", "subject_contains", "body_contains", "headers", "has_attachment", "reply_to_differs_from", "all", "any", "not", "except")
	actionKeys = set("type", "folder")
	// MatchOrder est l'ordre de sérialisation des critères.
	MatchOrder = []string{"from", "from_domain", "to", "subject_contains", "body_contains", "headers", "has_attachment", "reply_to_differs_from", "all", "any", "not", "except"}
	// RuleOrder est l'ordre de sérialisation des clés d'une règle.
	RuleOrder = []string{"id", "comment", "enabled", "priority", "mode", "accounts", "match", "action"}
)

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

type validator struct {
	issues []Issue
}

func (v *validator) add(path, format string, args ...any) {
	v.issues = append(v.issues, Issue{Path: path, Message: fmt.Sprintf(format, args...)})
}

func isNumber(x any) bool {
	switch x.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	}
	return false
}

func toFloat(x any) float64 {
	switch n := x.(type) {
	case int:
		return float64(n)
	case int8:
		return float64(n)
	case int16:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint8:
		return float64(n)
	case uint16:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	case float32:
		return float64(n)
	case float64:
		return n
	}
	return math.NaN()
}

func isScalar(x any) bool {
	switch x.(type) {
	case string, bool:
		return true
	}
	return isNumber(x)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func validValue(x any) bool {
	if s, ok := x.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return isScalar(x)
}

func (v *validator) text(path string, s string, max int) {
	if len([]rune(s)) > max {
		v.add(path, "est trop long (%d caractères maximum)", max)
	}
}

func (v *validator) values(path string, x any) {
	list, isList := x.([]any)
	if isList {
		if len(list) == 0 {
			v.add(path, "doit contenir au moins une valeur")
			return
		}
		if len(list) > MaxListItems {
			v.add(path, "contient trop de valeurs (%d maximum)", MaxListItems)
		}
		for _, item := range list {
			if !validValue(item) {
				v.add(path, "contient une valeur invalide")
				return
			}
			if s, ok := item.(string); ok {
				v.text(path, s, MaxTextLen)
			}
		}
		return
	}
	if !validValue(x) {
		v.add(path, "doit être une valeur ou une liste")
		return
	}
	if s, ok := x.(string); ok {
		v.text(path, s, MaxTextLen)
	}
}

func (v *validator) match(x any, path string, depth int) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add(path, "doit être un objet")
		return
	}
	if len(m) == 0 {
		v.add(path, "doit contenir au moins un critère")
		return
	}
	if depth > MaxDepth {
		v.add(path, "est imbriqué trop profondément (%d niveaux maximum)", MaxDepth)
		return
	}
	for _, k := range sortedKeys(m) {
		val := m[k]
		if !matchKeys[k] {
			v.add(path, "critère inconnu %q", k)
			continue
		}
		switch k {
		case "all", "any":
			list, ok := val.([]any)
			if !ok || len(list) == 0 {
				v.add(path+"."+k, "doit être une liste non vide")
				continue
			}
			if len(list) > MaxListItems {
				v.add(path+"."+k, "contient trop de conditions (%d maximum)", MaxListItems)
			}
			for i, child := range list {
				v.match(child, fmt.Sprintf("%s.%s[%d]", path, k, i+1), depth+1)
			}
		case "not", "except":
			v.match(val, path+"."+k, depth+1)
		case "headers":
			h, ok := val.(map[string]any)
			if !ok || len(h) == 0 {
				v.add(path+".headers", "doit être un objet non vide")
				continue
			}
			for _, name := range sortedKeys(h) {
				if strings.TrimSpace(name) == "" {
					v.add(path+".headers", "nom d'en-tête invalide")
					continue
				}
				v.values(path+".headers."+name, h[name])
			}
		case "has_attachment", "reply_to_differs_from":
			if _, ok := val.(bool); !ok {
				v.add(path+"."+k, "doit être booléen")
			}
		default:
			v.values(path+"."+k, val)
		}
	}
}

// Validate retourne la liste des problèmes du document (vide si valide). Le document est celui produit par
// un décodage YAML ou JSON (map[string]any, []any, string, bool, nombres).
func Validate(doc any) []Issue {
	v := &validator{}
	d, ok := doc.(map[string]any)
	if !ok {
		v.add("document", "doit être un objet")
		return v.issues
	}
	for _, k := range sortedKeys(d) {
		if k != "version" && k != "rules" {
			v.add("document", "clé inconnue %q", k)
		}
	}
	if n, ok := d["version"]; !ok || !isNumber(n) || toFloat(n) != 1 {
		v.add("version", "doit valoir 1")
	}
	list, ok := d["rules"].([]any)
	if !ok {
		v.add("rules", "doit être une liste")
		return v.issues
	}
	if len(list) > MaxRules {
		v.add("rules", "contient trop de règles (%d maximum)", MaxRules)
	}

	ids := map[string]bool{}
	for i, item := range list {
		p := fmt.Sprintf("rules[%d]", i+1)
		r, ok := item.(map[string]any)
		if !ok {
			v.add(p, "doit être un objet")
			continue
		}
		for _, k := range sortedKeys(r) {
			if !ruleKeys[k] {
				v.add(p, "clé inconnue %q", k)
			}
		}
		if id, ok := r["id"].(string); !ok || !idPattern.MatchString(id) {
			v.add(p+".id", "obligatoire (lettres, chiffres, _ et -)")
		} else {
			if len(id) > 64 {
				v.add(p+".id", "est trop long (64 caractères maximum)")
			}
			if ids[id] {
				v.add(p+".id", "dupliqué : %s", id)
			}
			ids[id] = true
		}
		if c, present := r["comment"]; present {
			if s, ok := c.(string); !ok {
				v.add(p+".comment", "doit être du texte")
			} else {
				v.text(p+".comment", s, MaxComment)
			}
		}
		if e, present := r["enabled"]; present {
			if _, ok := e.(bool); !ok {
				v.add(p+".enabled", "doit être booléen")
			}
		}
		if pr, present := r["priority"]; present {
			if f := toFloat(pr); !isNumber(pr) || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e9 {
				v.add(p+".priority", "doit être numérique")
			}
		}
		if m, present := r["mode"]; present && m != "decisive" && m != "advisory" {
			v.add(p+".mode", "invalide (decisive ou advisory)")
		}
		if a, present := r["accounts"]; present {
			list, ok := a.([]any)
			if !ok || len(list) == 0 {
				v.add(p+".accounts", "doit être une liste non vide")
			} else {
				for j, acc := range list {
					if s, ok := acc.(string); !ok || strings.TrimSpace(s) == "" {
						v.add(fmt.Sprintf("%s.accounts[%d]", p, j+1), "invalide")
					}
				}
			}
		}
		v.match(r["match"], p+".match", 1)

		action, ok := r["action"].(map[string]any)
		if !ok {
			v.add(p+".action", "doit être un objet")
			continue
		}
		for _, k := range sortedKeys(action) {
			if !actionKeys[k] {
				v.add(p+".action", "clé inconnue %q", k)
			}
		}
		t, _ := action["type"].(string)
		switch t {
		case "move", "review":
			if f, ok := action["folder"].(string); !ok || strings.TrimSpace(f) == "" {
				v.add(p+".action.folder", "obligatoire")
			} else {
				v.text(p+".action.folder", f, MaxTextLen)
			}
		case "none":
		default:
			v.add(p+".action.type", "invalide (move, review ou none)")
		}
	}
	return v.issues
}

// Warnings signale ce qui est valide mais probablement involontaire. knownAccounts peut être vide.
func Warnings(doc any, knownAccounts []string) []Issue {
	d, _ := doc.(map[string]any)
	list, _ := d["rules"].([]any)
	known := set(knownAccounts...)
	var out []Issue
	for i, item := range list {
		r, _ := item.(map[string]any)
		p := fmt.Sprintf("rules[%d]", i+1)
		if accs, ok := r["accounts"].([]any); ok && len(known) > 0 {
			for j, a := range accs {
				if s, _ := a.(string); !known[s] {
					out = append(out, Issue{fmt.Sprintf("%s.accounts[%d]", p, j+1),
						fmt.Sprintf("le compte « %s » est inconnu (aucune décision enregistrée pour ce compte)", s)})
				}
			}
		}
		action, _ := r["action"].(map[string]any)
		if r["mode"] == "advisory" && action["type"] != "none" {
			out = append(out, Issue{p + ".action", "règle indicative : l'action est ignorée, elle sert seulement d'indication dans le journal"})
		}
	}
	return out
}

// Normalize rend un document décodé depuis JSON comparable à un document décodé depuis YAML
// (les nombres entiers redeviennent des entiers).
func Normalize(x any) any {
	switch t := x.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = Normalize(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = Normalize(v)
		}
		return out
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return int64(t)
		}
		return t
	case int:
		return int64(t)
	}
	return x
}
