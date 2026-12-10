package rules

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// MaxFileSize borne la taille du fichier de règles lu ou écrit.
const MaxFileSize = 1 << 20

// Empty est le document d'un fichier de règles vierge.
func Empty() map[string]any {
	return map[string]any{"version": int64(1), "rules": []any{}}
}

// Revision identifie le contenu d'un fichier (détection des modifications concurrentes).
func Revision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// HasYAMLComments indique si le texte contient des commentaires « # » que l'écriture ne conservera pas.
func HasYAMLComments(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			return true
		}
	}
	return false
}

// Parse décode un fichier YAML. Un fichier vide donne un document vierge.
func Parse(data []byte) (any, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return Empty(), nil
	}
	var doc any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("YAML invalide : %s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if doc == nil {
		return Empty(), nil
	}
	if err := checkKeys(doc); err != nil {
		return nil, err
	}
	return Normalize(doc), nil
}

// checkKeys refuse les clés non textuelles, que le moteur ne saurait pas interpréter.
func checkKeys(x any) error {
	switch t := x.(type) {
	case map[string]any:
		for _, v := range t {
			if err := checkKeys(v); err != nil {
				return err
			}
		}
	case map[any]any:
		return errors.New("YAML invalide : les clés doivent être du texte")
	case []any:
		for _, v := range t {
			if err := checkKeys(v); err != nil {
				return err
			}
		}
	}
	return nil
}

var yamlKeywords = map[string]bool{"y": true, "yes": true, "n": true, "no": true, "on": true, "off": true,
	"true": true, "false": true, "null": true, "~": true}

// plainSafe indique si une chaîne peut être écrite sans guillemets en étant relue à l'identique
// par YAML 1.1 (libyaml, utilisé par le moteur) comme par YAML 1.2.
func plainSafe(s string) bool {
	if s == "" || yamlKeywords[strings.ToLower(s)] {
		return false
	}
	for i, r := range s {
		letter := unicode.IsLetter(r)
		switch {
		case i == 0 && !letter && r != '_':
			return false
		case letter || unicode.IsDigit(r):
		case strings.ContainsRune("_@.+/-", r):
		case r == ' ' && i < len(s)-1:
		default:
			return false
		}
	}
	return true
}

func stringNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if strings.Contains(s, "\n") {
		return n // le sérialiseur choisit un bloc littéral ou des guillemets
	}
	if !plainSafe(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

func scalarNode(x any) *yaml.Node {
	switch t := x.(type) {
	case string:
		return stringNode(t)
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(t)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(t, 10)}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(t)}
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(int64(t), 10)}
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(t, 'g', -1, 64)}
	}
	return stringNode(fmt.Sprint(x))
}

func key(k string) *yaml.Node { return stringNode(k) }

// orderedKeys retourne les clés de m : d'abord celles de order (dans cet ordre), puis les autres triées.
func orderedKeys(m map[string]any, order []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range order {
		if _, ok := m[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func listNode(x any) *yaml.Node {
	items, ok := x.([]any)
	if !ok {
		items = []any{x}
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, item := range items {
		n.Content = append(n.Content, scalarNode(item))
	}
	return n
}

func matchNode(m map[string]any) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, k := range orderedKeys(m, MatchOrder) {
		var v *yaml.Node
		switch k {
		case "all", "any":
			v = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			for _, child := range m[k].([]any) {
				v.Content = append(v.Content, matchNode(child.(map[string]any)))
			}
		case "not", "except":
			v = matchNode(m[k].(map[string]any))
		case "headers":
			h := m[k].(map[string]any)
			v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			for _, name := range sortedKeys(h) {
				v.Content = append(v.Content, key(name), listNode(h[name]))
			}
		case "has_attachment", "reply_to_differs_from":
			v = scalarNode(m[k])
		default:
			v = listNode(m[k])
		}
		n.Content = append(n.Content, key(k), v)
	}
	return n
}

func ruleNode(r map[string]any) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, k := range orderedKeys(r, RuleOrder) {
		var v *yaml.Node
		switch k {
		case "match":
			v = matchNode(r[k].(map[string]any))
		case "action":
			a := r[k].(map[string]any)
			v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			for _, ak := range orderedKeys(a, []string{"type", "folder"}) {
				v.Content = append(v.Content, key(ak), scalarNode(a[ak]))
			}
		case "accounts":
			v = listNode(r[k])
		default:
			v = scalarNode(r[k])
		}
		n.Content = append(n.Content, key(k), v)
	}
	return n
}

// Emit sérialise un document valide : ordre des clés stable, listes courtes sur une ligne.
// Le document doit avoir été validé (Validate) au préalable.
func Emit(doc any) ([]byte, error) {
	d, ok := doc.(map[string]any)
	if !ok {
		return nil, errors.New("document invalide")
	}
	rules := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	list, _ := d["rules"].([]any)
	for _, r := range list {
		rules.Content = append(rules.Content, ruleNode(r.(map[string]any)))
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		key("version"), scalarNode(int64(1)), key("rules"), rules,
	}}
	if len(rules.Content) == 0 {
		rules.Style = yaml.FlowStyle
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > MaxFileSize {
		return nil, errors.New("le fichier de règles dépasse la taille maximale")
	}
	return buf.Bytes(), nil
}

// RoundTrips vérifie que le YAML produit se relit en un document valide qui se réécrit à l'identique
// (garde-fou contre une erreur du sérialiseur : on n'écrit jamais un fichier que l'on ne sait pas relire).
func RoundTrips(data []byte) error {
	back, err := Parse(data)
	if err != nil {
		return err
	}
	if issues := Validate(back); len(issues) > 0 {
		return fmt.Errorf("le YAML produit est invalide : %s", issues[0])
	}
	again, err := Emit(back)
	if err != nil {
		return err
	}
	if !bytes.Equal(again, data) {
		return errors.New("le YAML produit ne se relit pas à l'identique")
	}
	return nil
}
