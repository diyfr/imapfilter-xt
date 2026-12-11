// Package llmconfig parses, validates and serializes the engine's llm.yaml file.
package llmconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const MaxFileSize = 1 << 20

var (
	envNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	categoryPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	rootKeys        = keySet(
		"version", "enabled", "url", "api_key_env", "models", "model", "categories",
		"response_format", "system_prompt", "min_confidence", "timeout_seconds", "apply",
		"max_calls_per_run", "rate_limit_max_retries", "rate_limit_initial_delay",
		"temperature", "truncation",
	)
	categoryKeys    = keySet("name", "folder", "action", "description")
	truncationKeys = keySet("from", "subject", "body")
	rootOrder = []string{
		"version", "enabled", "url", "api_key_env", "models", "model", "categories",
		"apply", "min_confidence", "max_calls_per_run", "timeout_seconds", "response_format",
		"temperature", "system_prompt", "truncation", "rate_limit_max_retries", "rate_limit_initial_delay",
	}
)

type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (i Issue) String() string { return i.Path + " " + i.Message }

func keySet(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

func Empty() map[string]any {
	return map[string]any{"version": int64(1), "enabled": false}
}

func Sanitize(value any) map[string]any {
	doc, ok := Normalize(value).(map[string]any)
	if !ok {
		return Empty()
	}
	out := make(map[string]any)
	for key, item := range doc {
		if !rootKeys[key] {
			continue
		}
		switch key {
		case "api_key_env":
			if name, ok := item.(string); !ok || (name != "" && !envNamePattern.MatchString(name)) {
				continue
			}
		case "url":
			raw, ok := item.(string)
			parsed, err := url.Parse(raw)
			if !ok || err != nil || parsed.User != nil {
				continue
			}
		case "categories":
			items, ok := item.([]any)
			if !ok {
				continue
			}
			categories := make([]any, 0, len(items))
			for _, entry := range items {
				category, ok := entry.(map[string]any)
				if !ok {
					continue
				}
				safe := make(map[string]any)
				for name, value := range category {
					if categoryKeys[name] {
						safe[name] = value
					}
				}
				categories = append(categories, safe)
			}
			out[key] = categories
			continue
		case "truncation":
			fields, ok := item.(map[string]any)
			if !ok {
				continue
			}
			safe := make(map[string]any)
			for name, value := range fields {
				if truncationKeys[name] {
					safe[name] = value
				}
			}
			out[key] = safe
			continue
		}
		out[key] = item
	}
	return out
}

func Revision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func HasYAMLComments(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		var quote rune
		escaped := false
		for i, r := range line {
			if escaped {
				escaped = false
				continue
			}
			if quote == '"' && r == '\\' {
				escaped = true
				continue
			}
			if quote != 0 {
				if r == quote {
					quote = 0
				}
				continue
			}
			if r == '"' || r == '\'' {
				quote = r
				continue
			}
			if r == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				return true
			}
		}
	}
	return false
}

func Parse(data []byte) (map[string]any, error) {
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("le fichier dépasse %d Mo", MaxFileSize>>20)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Empty(), nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("YAML invalide : %s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("YAML invalide : plusieurs documents ne sont pas autorisés")
		}
		return nil, fmt.Errorf("YAML invalide : %s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if len(root.Content) == 0 || root.Content[0].Tag == "!!null" {
		return Empty(), nil
	}
	if err := checkNode(&root, 0); err != nil {
		return nil, err
	}
	var value any
	if err := root.Decode(&value); err != nil {
		return nil, fmt.Errorf("YAML invalide : %s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	doc, ok := Normalize(value).(map[string]any)
	if !ok {
		return nil, errors.New("YAML invalide : le document doit être un objet")
	}
	return doc, nil
}

func checkNode(node *yaml.Node, depth int) error {
	if depth > 64 {
		return errors.New("YAML invalide : imbrication trop profonde")
	}
	if node.Kind == yaml.AliasNode {
		return errors.New("YAML invalide : les alias ne sont pas pris en charge")
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return errors.New("YAML invalide : les clés doivent être du texte")
			}
			if err := checkNode(node.Content[i+1], depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, child := range node.Content {
		if err := checkNode(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func Normalize(value any) any {
	switch x := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = Normalize(v)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			name, ok := k.(string)
			if !ok {
				continue
			}
			out[name] = Normalize(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = Normalize(v)
		}
		return out
	case int:
		return int64(x)
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return x
		}
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return int64(x)
		}
		return x
	default:
		return value
	}
}

type validator struct {
	issues []Issue
}

func (v *validator) add(path, message string) {
	v.issues = append(v.issues, Issue{Path: path, Message: message})
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func number(value any) (float64, bool) {
	switch n := value.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func (v *validator) numeric(m map[string]any, key, path string, min, max float64, integer bool) {
	value, present := m[key]
	if !present {
		return
	}
	n, ok := number(value)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < min || n > max || (integer && n != math.Trunc(n)) {
		suffix := ""
		if integer {
			suffix = " (entier)"
		}
		v.add(path, fmt.Sprintf("doit être un nombre compris entre %v et %v%s", min, max, suffix))
	}
}

func (v *validator) optionalText(m map[string]any, key, path string, max int) {
	value, present := m[key]
	if !present {
		return
	}
	s, ok := value.(string)
	if !ok {
		v.add(path, "doit être du texte")
		return
	}
	if utf8.RuneCountInString(s) > max {
		v.add(path, fmt.Sprintf("est trop long (%d caractères maximum)", max))
	}
}

func (v *validator) models(value any, path string, required bool) {
	var names []string
	switch x := value.(type) {
	case string:
		for _, name := range strings.Split(x, ",") {
			name = strings.TrimSpace(name)
			if name != "" {
				names = append(names, name)
			}
		}
	case []any:
		for i, item := range x {
			name, ok := item.(string)
			if !ok || strings.TrimSpace(name) == "" {
				v.add(fmt.Sprintf("%s[%d]", path, i+1), "doit être un nom de modèle non vide")
				continue
			}
			if utf8.RuneCountInString(name) > 200 {
				v.add(fmt.Sprintf("%s[%d]", path, i+1), "est trop long (200 caractères maximum)")
			}
			names = append(names, strings.TrimSpace(name))
		}
	default:
		v.add(path, "doit être un texte ou une liste de textes")
		return
	}
	if required && len(names) == 0 {
		v.add(path, "au moins un modèle est obligatoire")
	}
	if len(names) > 50 {
		v.add(path, "contient trop de modèles (50 maximum)")
	}
}

func (v *validator) categories(value any, required bool) {
	list, ok := value.([]any)
	if !ok {
		v.add("categories", "doit être une liste")
		return
	}
	if required && len(list) == 0 {
		v.add("categories", "doit contenir au moins une catégorie")
	}
	if len(list) > 100 {
		v.add("categories", "contient trop de catégories (100 maximum)")
	}
	names := map[string]bool{}
	for i, item := range list {
		path := fmt.Sprintf("categories[%d]", i+1)
		category, ok := item.(map[string]any)
		if !ok {
			v.add(path, "doit être un objet")
			continue
		}
		for _, key := range sortedKeys(category) {
			if !categoryKeys[key] {
				v.add(path, fmt.Sprintf("clé inconnue %q", key))
			}
		}
		name, hasName := category["name"]
		nameText, nameOK := name.(string)
		if !hasName || !nameOK || !categoryPattern.MatchString(nameText) {
			v.add(path+".name", "obligatoire (lettres, chiffres, _ et -)")
		} else if names[nameText] {
			v.add(path+".name", "dupliqué : "+nameText)
		} else {
			names[nameText] = true
		}
		folder, hasFolder := category["folder"]
		folderText, folderOK := folder.(string)
		if !hasFolder || !folderOK || strings.TrimSpace(folderText) == "" {
			v.add(path+".folder", "obligatoire")
		} else if utf8.RuneCountInString(folderText) > 500 {
			v.add(path+".folder", "est trop long (500 caractères maximum)")
		}
		if action, exists := category["action"]; exists && action != "move" && action != "review" {
			v.add(path+".action", "doit être move ou review")
		}
		v.optionalText(category, "description", path+".description", 2000)
	}
}

func Validate(value any) []Issue {
	doc, ok := value.(map[string]any)
	if !ok {
		return []Issue{{Path: "document", Message: "doit être un objet"}}
	}
	v := &validator{}
	for _, key := range sortedKeys(doc) {
		if !rootKeys[key] {
			v.add("document", fmt.Sprintf("clé inconnue %q", key))
		}
	}
	version, present := number(doc["version"])
	if !present || version != 1 {
		v.add("version", "doit valoir 1")
	}
	if enabled, exists := doc["enabled"]; exists {
		if _, ok := enabled.(bool); !ok {
			v.add("enabled", "doit être booléen")
		}
	}
	if apply, exists := doc["apply"]; exists {
		if _, ok := apply.(bool); !ok {
			v.add("apply", "doit être booléen")
		}
	}
	active := doc["enabled"] != false
	urlValue, hasURL := doc["url"]
	if !hasURL && active {
		v.add("url", "http:// ou https:// est obligatoire quand le LLM est activé")
	} else if hasURL {
		text, ok := urlValue.(string)
		if ok && text == "" && !active {
			// Une configuration désactivée peut ne pas avoir d'endpoint.
		} else if parsed, err := url.Parse(text); !ok || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
			v.add("url", "doit être une URL http(s) valide sans identifiants intégrés")
		} else if utf8.RuneCountInString(text) > 2048 {
			v.add("url", "est trop longue (2048 caractères maximum)")
		}
	}
	if key, exists := doc["api_key_env"]; exists {
		text, ok := key.(string)
		if !ok || (text != "" && !envNamePattern.MatchString(text)) {
			v.add("api_key_env", "doit être un nom de variable d’environnement valide")
		}
	}

	models, hasModels := doc["models"]
	modelPath := "models"
	if !hasModels {
		models, hasModels = doc["model"]
		modelPath = "model"
	}
	if hasModels {
		v.models(models, modelPath, active)
	} else if active {
		v.add("models", "au moins un modèle est obligatoire")
	}
	categories, hasCategories := doc["categories"]
	if hasCategories {
		v.categories(categories, active)
	} else if active {
		v.add("categories", "doit contenir au moins une catégorie")
	}

	if format, exists := doc["response_format"]; exists &&
		format != "json_object" && format != "json_schema" && format != "none" {
		v.add("response_format", "doit être json_object, json_schema ou none")
	}
	v.optionalText(doc, "system_prompt", "system_prompt", 20000)
	v.numeric(doc, "min_confidence", "min_confidence", 0, 1, false)
	v.numeric(doc, "timeout_seconds", "timeout_seconds", 1, 3600, true)
	v.numeric(doc, "max_calls_per_run", "max_calls_per_run", 1, 100000, true)
	v.numeric(doc, "rate_limit_max_retries", "rate_limit_max_retries", 0, 10, true)
	v.numeric(doc, "rate_limit_initial_delay", "rate_limit_initial_delay", 0, 300, false)
	if temperature, exists := doc["temperature"]; exists {
		if temperature != false && temperature != "none" {
			n, ok := number(temperature)
			if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 2 {
				v.add("temperature", "doit être false, none ou un nombre compris entre 0 et 2")
			}
		}
	}
	if truncation, exists := doc["truncation"]; exists {
		fields, ok := truncation.(map[string]any)
		if !ok {
			v.add("truncation", "doit être un objet")
		} else {
			for _, key := range sortedKeys(fields) {
				if !truncationKeys[key] {
					v.add("truncation", fmt.Sprintf("clé inconnue %q", key))
				}
			}
			for _, key := range []string{"from", "subject", "body"} {
				v.numeric(fields, key, "truncation."+key, 0, 100000, true)
			}
		}
	}
	return v.issues
}

func Warnings(value any) []Issue {
	doc, ok := value.(map[string]any)
	if !ok {
		return []Issue{}
	}
	if doc["enabled"] == false {
		return []Issue{}
	}
	var out []Issue
	if doc["apply"] == true {
		out = append(out, Issue{Path: "apply", Message: "les décisions du LLM peuvent entraîner des déplacements automatiques"})
	}
	if raw, ok := doc["url"].(string); ok {
		if parsed, err := url.Parse(raw); err == nil && parsed.Hostname() != "" {
			host := strings.ToLower(parsed.Hostname())
			if host != "localhost" && host != "127.0.0.1" && host != "::1" {
				out = append(out, Issue{Path: "url", Message: "vérifiez les règles de confidentialité du service : des données de messages peuvent lui être transmises"})
			}
		}
	}
	return out
}

func Emit(value any) ([]byte, error) {
	if issues := Validate(value); len(issues) > 0 {
		return nil, fmt.Errorf("configuration invalide : %s", issues[0])
	}
	node, err := documentNode(Normalize(value))
	if err != nil {
		return nil, err
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("le fichier dépasse %d Mo", MaxFileSize>>20)
	}
	if err := RoundTrips(data); err != nil {
		return nil, err
	}
	return data, nil
}

func RoundTrips(data []byte) error {
	doc, err := Parse(data)
	if err != nil {
		return err
	}
	if issues := Validate(doc); len(issues) > 0 {
		return fmt.Errorf("le YAML produit est invalide : %s", issues[0])
	}
	node, err := documentNode(doc)
	if err != nil {
		return err
	}
	again, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	if !bytes.Equal(again, data) {
		return errors.New("le YAML produit ne se relit pas à l’identique")
	}
	return nil
}

func documentNode(value any) (*yaml.Node, error) {
	doc, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("configuration invalide : le document doit être un objet")
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range orderedKeys(doc, rootOrder) {
		root.Content = append(root.Content, keyNode(key))
		node, err := valueNode(doc[key], key)
		if err != nil {
			return nil, err
		}
		root.Content = append(root.Content, node)
	}
	return root, nil
}

func orderedKeys(m map[string]any, order []string) []string {
	seen := map[string]bool{}
	keys := make([]string, 0, len(m))
	for _, key := range order {
		if _, ok := m[key]; ok {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	var rest []string
	for key := range m {
		if !seen[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

func keyNode(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func valueNode(value any, parent string) (*yaml.Node, error) {
	switch x := value.(type) {
	case map[string]any:
		order := []string(nil)
		if parent == "categories" {
			order = []string{"name", "folder", "action", "description"}
		} else if parent == "truncation" {
			order = []string{"from", "subject", "body"}
		}
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, key := range orderedKeys(x, order) {
			child, err := valueNode(x[key], key)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, keyNode(key), child)
		}
		return node, nil
	case []any:
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range x {
			childParent := ""
			if parent == "categories" {
				childParent = "categories"
			}
			child, err := valueNode(item, childParent)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
		return node, nil
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: x, Style: yaml.DoubleQuotedStyle}, nil
	case bool:
		value := "false"
		if x {
			value = "true"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: value}, nil
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(x)}, nil
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(x)}, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, errors.New("configuration invalide : nombre non fini")
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: fmt.Sprintf("%g", x)}, nil
	default:
		return nil, fmt.Errorf("configuration invalide : type %T non pris en charge", value)
	}
}
