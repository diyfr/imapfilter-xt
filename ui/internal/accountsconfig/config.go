// Package accountsconfig parses, validates and serializes the engine's accounts.yaml file.
package accountsconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	MaxFileSize = 1 << 20
	maxAccounts = 100
)

var (
	idPattern       = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	envNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	uidValidityText = regexp.MustCompile(`^[0-9]+$`)
	rootKeys        = keySet("version", "accounts")
	accountKeys     = keySet(
		"id", "server", "username", "ssl", "mailbox", "uidvalidity", "port",
		"tls_verify", "create_folders", "expunge", "secret_env", "llm",
	)
	accountOrder = []string{
		"id", "server", "username", "ssl", "mailbox", "uidvalidity", "port",
		"tls_verify", "create_folders", "expunge", "secret_env", "llm",
	}
)

type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func keySet(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, key := range keys {
		out[key] = true
	}
	return out
}

func Empty() map[string]any {
	return map[string]any{"version": int64(1), "accounts": []any{}}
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

func Normalize(value any) any {
	switch x := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			out[key] = Normalize(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			name, ok := key.(string)
			if ok {
				out[name] = Normalize(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = Normalize(item)
		}
		return out
	case int:
		return int64(x)
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return int64(x)
		}
	}
	return value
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
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return errors.New("YAML invalide : les clés doivent être du texte")
			}
			if seen[key.Value] {
				return fmt.Errorf("YAML invalide : clé dupliquée %q", key.Value)
			}
			seen[key.Value] = true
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

func Sanitize(value any) map[string]any {
	doc, ok := Normalize(value).(map[string]any)
	if !ok {
		return Empty()
	}
	out := make(map[string]any)
	for key, item := range doc {
		if key == "version" {
			if _, ok := number(item); ok {
				out[key] = item
			}
			continue
		}
		if key != "accounts" {
			continue
		}
		accounts, ok := item.([]any)
		if !ok {
			continue
		}
		safeAccounts := make([]any, 0, len(accounts))
		for _, raw := range accounts {
			account, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			safe := make(map[string]any)
			for name, value := range account {
				if !accountKeys[name] {
					continue
				}
				switch name {
				case "id", "server", "username", "mailbox":
					if _, ok := value.(string); !ok {
						continue
					}
				case "secret_env":
					env, ok := value.(string)
					if !ok || (env != "" && !envNamePattern.MatchString(env)) {
						continue
					}
				case "ssl", "tls_verify", "create_folders", "expunge", "llm":
					if _, ok := value.(bool); !ok {
						continue
					}
				case "port":
					if _, ok := number(value); !ok {
						continue
					}
				case "uidvalidity":
					if _, numeric := number(value); !numeric {
						if _, text := value.(string); !text {
							continue
						}
					}
				}
				safe[name] = value
			}
			safeAccounts = append(safeAccounts, safe)
		}
		out[key] = safeAccounts
	}
	return out
}

type validator struct {
	issues []Issue
}

func (v *validator) add(path, message string) {
	v.issues = append(v.issues, Issue{Path: path, Message: message})
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func number(value any) (float64, bool) {
	switch n := value.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	default:
		return 0, false
	}
}

func (v *validator) text(value any, path string, max int) {
	s, ok := value.(string)
	if !ok || strings.TrimSpace(s) == "" {
		v.add(path, "obligatoire")
		return
	}
	if utf8.RuneCountInString(s) > max {
		v.add(path, fmt.Sprintf("est trop long (%d caractères maximum)", max))
	}
}

func (v *validator) boolean(account map[string]any, key, path string) {
	if value, ok := account[key]; ok {
		if _, ok := value.(bool); !ok {
			v.add(path, "doit être booléen")
		}
	}
}

func (v *validator) integer(account map[string]any, key, path string, min, max float64) {
	value, exists := account[key]
	if !exists {
		return
	}
	n, ok := number(value)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < min || n > max || n != math.Trunc(n) {
		v.add(path, fmt.Sprintf("doit être un entier compris entre %d et %d", int64(min), int64(max)))
	}
}

func (v *validator) uidValidity(value any, path string) {
	if text, ok := value.(string); ok {
		if !uidValidityText.MatchString(text) {
			v.add(path, "doit être un UIDVALIDITY numérique positif")
			return
		}
		n, err := strconv.ParseUint(text, 10, 32)
		if err != nil || n == 0 {
			v.add(path, "doit être compris entre 1 et 4294967295")
		}
		return
	}
	n, ok := number(value)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 1 || n > 4294967295 || n != math.Trunc(n) {
		v.add(path, "doit être compris entre 1 et 4294967295")
	}
}

func validServer(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, " \t\r\n/\\") ||
		strings.Contains(value, "://") {
		return false
	}
	if net.ParseIP(value) != nil {
		return true
	}
	if len(value) > 253 || strings.HasPrefix(value, ".") || strings.HasSuffix(value, ".") {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') &&
				!(r >= '0' && r <= '9') && r != '-' {
				return false
			}
		}
	}
	return true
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
	version, ok := number(doc["version"])
	if !ok || version != 1 {
		v.add("version", "doit valoir 1")
	}
	list, ok := doc["accounts"].([]any)
	if !ok {
		v.add("accounts", "doit être une liste")
		return v.issues
	}
	if len(list) == 0 {
		v.add("accounts", "doit contenir au moins un compte")
	}
	if len(list) > maxAccounts {
		v.add("accounts", fmt.Sprintf("contient trop de comptes (%d maximum)", maxAccounts))
	}

	ids := map[string]bool{}
	for i, item := range list {
		path := fmt.Sprintf("accounts[%d]", i+1)
		account, ok := item.(map[string]any)
		if !ok {
			v.add(path, "doit être un objet")
			continue
		}
		for _, key := range sortedKeys(account) {
			if !accountKeys[key] {
				v.add(path, fmt.Sprintf("clé inconnue %q", key))
			}
		}
		id, hasID := account["id"]
		name, nameOK := id.(string)
		if !hasID || !nameOK || !idPattern.MatchString(name) || len(name) > 64 {
			v.add(path+".id", "obligatoire (lettres, chiffres, _ et - ; 64 caractères maximum)")
		} else if ids[name] {
			v.add(path+".id", "dupliqué : "+name)
		} else {
			ids[name] = true
		}
		v.text(account["server"], path+".server", 253)
		if server, ok := account["server"].(string); ok && !validServer(server) {
			v.add(path+".server", "doit être un nom d’hôte ou une adresse IP valide")
		}
		v.text(account["username"], path+".username", 500)
		v.text(account["mailbox"], path+".mailbox", 500)
		secret, secretExists := account["secret_env"]
		secretName, secretOK := secret.(string)
		if !secretExists || !secretOK || len(secretName) > 128 || !envNamePattern.MatchString(secretName) {
			v.add(path+".secret_env", "doit être un nom de variable d’environnement valide (128 caractères maximum)")
		}
		v.boolean(account, "ssl", path+".ssl")
		v.boolean(account, "tls_verify", path+".tls_verify")
		v.boolean(account, "create_folders", path+".create_folders")
		v.boolean(account, "expunge", path+".expunge")
		v.boolean(account, "llm", path+".llm")
		v.integer(account, "port", path+".port", 1, 65535)
		if value, exists := account["uidvalidity"]; exists {
			v.uidValidity(value, path+".uidvalidity")
		}
	}
	return v.issues
}

func Warnings(value any) []Issue {
	doc, ok := value.(map[string]any)
	if !ok {
		return []Issue{}
	}
	list, _ := doc["accounts"].([]any)
	var out []Issue
	for i, item := range list {
		account, ok := item.(map[string]any)
		if !ok {
			continue
		}
		path := fmt.Sprintf("accounts[%d]", i+1)
		if account["ssl"] == false {
			out = append(out, Issue{Path: path + ".ssl", Message: "les identifiants IMAP ne seront pas protégés par SSL/TLS"})
		}
		if account["tls_verify"] == false {
			out = append(out, Issue{Path: path + ".tls_verify", Message: "le certificat TLS du serveur ne sera pas vérifié"})
		}
		if account["create_folders"] == true {
			out = append(out, Issue{Path: path + ".create_folders", Message: "le moteur pourra créer des dossiers IMAP manquants"})
		}
		if account["expunge"] == false {
			out = append(out, Issue{Path: path + ".expunge", Message: "les messages marqués \\Deleted resteront dans la boîte source après déplacement"})
		}
	}
	return out
}

func Emit(value any) ([]byte, error) {
	if issues := Validate(value); len(issues) > 0 {
		return nil, fmt.Errorf("configuration invalide : %s", issues[0].Message)
	}
	doc, ok := Normalize(value).(map[string]any)
	if !ok {
		return nil, errors.New("configuration invalide : le document doit être un objet")
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	root.Content = append(root.Content,
		keyNode("version"), valueNode(doc["version"]),
		keyNode("accounts"), accountListNode(doc["accounts"]),
	)
	data, err := yaml.Marshal(root)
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

func accountListNode(value any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	list, _ := value.([]any)
	for _, item := range list {
		account, _ := item.(map[string]any)
		entry := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, key := range accountOrder {
			value, exists := account[key]
			if !exists {
				continue
			}
			entry.Content = append(entry.Content, keyNode(key), valueNode(value))
		}
		node.Content = append(node.Content, entry)
	}
	return node
}

func keyNode(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func valueNode(value any) *yaml.Node {
	switch x := value.(type) {
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: x, Style: yaml.DoubleQuotedStyle}
	case bool:
		text := "false"
		if x {
			text = "true"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: text}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(x)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(x, 10)}
	case float64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(x, 'g', -1, 64)}
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: fmt.Sprint(value), Style: yaml.DoubleQuotedStyle}
	}
}

func RoundTrips(data []byte) error {
	doc, err := Parse(data)
	if err != nil {
		return err
	}
	if issues := Validate(doc); len(issues) > 0 {
		return fmt.Errorf("le YAML produit est invalide : %s", issues[0].Message)
	}
	next, err := emitDocument(doc)
	if err != nil {
		return err
	}
	if !bytes.Equal(next, data) {
		return errors.New("le YAML produit ne se relit pas à l’identique")
	}
	return nil
}

func emitDocument(doc map[string]any) ([]byte, error) {
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	root.Content = append(root.Content,
		keyNode("version"), valueNode(doc["version"]),
		keyNode("accounts"), accountListNode(doc["accounts"]),
	)
	return yaml.Marshal(root)
}
