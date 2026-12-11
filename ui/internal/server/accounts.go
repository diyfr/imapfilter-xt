package server

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"imapfilter-xt/ui/internal/accountsconfig"
)

var accountsBackupName = regexp.MustCompile(`^accounts-(\d{8}T\d{6}Z)-([0-9a-f]{16})\.yaml$`)

type accountsFile struct {
	path string
	mu   sync.Mutex
	now  func() time.Time
}

func newAccountsFile(path string) *accountsFile {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return &accountsFile{path: path, now: time.Now}
}

func (f *accountsFile) historyDir() string { return f.path + ".history" }

func (f *accountsFile) read() (data []byte, mod time.Time, exists bool, err error) {
	info, err := os.Stat(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if info.Size() > accountsconfig.MaxFileSize {
		return nil, time.Time{}, true, fmt.Errorf("le fichier dépasse %d Mo", accountsconfig.MaxFileSize>>20)
	}
	data, err = os.ReadFile(f.path)
	return data, info.ModTime(), true, err
}

type accountsState struct {
	Available       bool                   `json:"available"`
	Reason          string                 `json:"reason,omitempty"`
	File            string                 `json:"file"`
	Exists          bool                   `json:"exists"`
	Writable        bool                   `json:"writable"`
	Revision        string                 `json:"revision"`
	ModTime         string                 `json:"mod_time,omitempty"`
	Doc             any                    `json:"doc"`
	ParseError      string                 `json:"parse_error,omitempty"`
	Issues          []accountsconfig.Issue `json:"issues"`
	Warnings        []accountsconfig.Issue `json:"warnings"`
	YAML            string                 `json:"yaml"`
	HasYAMLComments bool                   `json:"has_yaml_comments"`
}

func accountsStateFromBytes(data []byte) accountsState {
	st := accountsState{
		Issues:          []accountsconfig.Issue{},
		Warnings:        []accountsconfig.Issue{},
		HasYAMLComments: accountsconfig.HasYAMLComments(data),
	}
	doc, err := accountsconfig.Parse(data)
	if err != nil {
		st.ParseError = err.Error()
		return st
	}
	st.Doc = accountsconfig.Sanitize(doc)
	st.Issues = accountsconfig.Validate(doc)
	if len(st.Issues) == 0 {
		st.Warnings = accountsconfig.Warnings(doc)
		serialized, err := accountsconfig.Emit(doc)
		if err != nil {
			st.Issues = []accountsconfig.Issue{{Path: "configuration", Message: err.Error()}}
			return st
		}
		st.YAML = string(serialized)
	}
	return st
}

func (s *Server) accountsAvailable(w http.ResponseWriter) bool {
	if s.accounts == nil {
		writeJSON(w, http.StatusOK, accountsState{
			Reason:   "éditeur désactivé : MAILFILTER_ACCOUNTS n'est pas défini",
			Doc:      accountsconfig.Empty(),
			Issues:   []accountsconfig.Issue{},
			Warnings: []accountsconfig.Issue{},
		})
		return false
	}
	dir := filepath.Dir(s.accounts.path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		writeJSON(w, http.StatusOK, accountsState{
			File:     filepath.Base(s.accounts.path),
			Reason:   "dossier de configuration introuvable (le volume de configuration est-il monté ?)",
			Doc:      accountsconfig.Empty(),
			Issues:   []accountsconfig.Issue{},
			Warnings: []accountsconfig.Issue{},
		})
		return false
	}
	return true
}

func (s *Server) getAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.accountsAvailable(w) {
		return
	}
	data, mod, exists, err := s.accounts.read()
	if err != nil {
		log.Printf("lecture de accounts.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "lecture de accounts.yaml impossible : "+err.Error())
		return
	}
	st := accountsStateFromBytes(data)
	if !exists {
		st.Doc = accountsconfig.Empty()
		st.Revision = "absent"
	} else {
		st.Revision = accountsconfig.Revision(data)
		st.ModTime = mod.UTC().Format(time.RFC3339)
	}
	st.Available, st.Exists, st.File = true, exists, filepath.Base(s.accounts.path)
	st.Writable = dirWritable(filepath.Dir(s.accounts.path))
	writeJSON(w, http.StatusOK, st)
}

type accountsValidateRequest struct {
	Doc any `json:"doc"`
}

type accountsValidateResponse struct {
	OK       bool                   `json:"ok"`
	Issues   []accountsconfig.Issue `json:"issues"`
	Warnings []accountsconfig.Issue `json:"warnings"`
	YAML     string                 `json:"yaml,omitempty"`
}

func (s *Server) validateAccounts(w http.ResponseWriter, r *http.Request) {
	if s.accounts == nil {
		writeError(w, http.StatusNotFound, "éditeur de comptes désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req accountsValidateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := accountsconfig.Normalize(req.Doc)
	resp := accountsValidateResponse{
		Issues:   accountsconfig.Validate(doc),
		Warnings: []accountsconfig.Issue{},
	}
	if len(resp.Issues) == 0 {
		resp.OK = true
		resp.Warnings = accountsconfig.Warnings(doc)
		data, err := accountsconfig.Emit(doc)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		resp.YAML = string(data)
	}
	if resp.Issues == nil {
		resp.Issues = []accountsconfig.Issue{}
	}
	writeJSON(w, http.StatusOK, resp)
}

type accountsSaveRequest struct {
	Doc      any    `json:"doc"`
	Revision string `json:"revision"`
}

type accountsSaveResponse struct {
	Revision  string `json:"revision"`
	SavedAt   string `json:"saved_at"`
	Unchanged bool   `json:"unchanged,omitempty"`
	Backup    string `json:"backup,omitempty"`
	YAML      string `json:"yaml"`
}

func (f *accountsFile) backups() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(f.historyDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []os.DirEntry
	for _, entry := range entries {
		if !entry.IsDir() && accountsBackupName.MatchString(entry.Name()) {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() > out[j].Name() })
	return out, nil
}

func (f *accountsFile) backup(old []byte) (string, error) {
	if err := os.MkdirAll(f.historyDir(), 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("accounts-%s-%s.yaml", f.now().UTC().Format("20060102T150405Z"), accountsconfig.Revision(old))
	if err := writeAtomicPattern(filepath.Join(f.historyDir(), name), old, 0o644, ".accounts-*.tmp"); err != nil {
		return "", err
	}
	entries, err := f.backups()
	if err != nil {
		log.Printf("lecture de l'historique accounts.yaml : %v", err)
		return name, nil
	}
	if len(entries) > keepBackups {
		for _, entry := range entries[keepBackups:] {
			if err := os.Remove(filepath.Join(f.historyDir(), entry.Name())); err != nil {
				log.Printf("suppression d'une ancienne sauvegarde accounts.yaml : %v", err)
			}
		}
	}
	return name, nil
}

func (s *Server) saveAccounts(w http.ResponseWriter, r *http.Request) {
	if s.accounts == nil {
		writeError(w, http.StatusNotFound, "éditeur de comptes désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req accountsSaveRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := accountsconfig.Normalize(req.Doc)
	if issues := accountsconfig.Validate(doc); len(issues) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "configuration des comptes invalide", "issues": issues})
		return
	}
	data, err := accountsconfig.Emit(doc)
	if err != nil {
		log.Printf("sérialisation de accounts.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "sérialisation impossible : "+err.Error())
		return
	}

	f := s.accounts
	f.mu.Lock()
	defer f.mu.Unlock()
	old, _, exists, err := f.read()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lecture de accounts.yaml impossible : "+err.Error())
		return
	}
	current := "absent"
	if exists {
		current = accountsconfig.Revision(old)
	}
	if req.Revision != current {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":            "accounts.yaml a été modifié depuis son chargement",
			"current_revision": current,
		})
		return
	}
	resp := accountsSaveResponse{
		YAML:     string(data),
		SavedAt:  f.now().UTC().Format(time.RFC3339),
		Revision: accountsconfig.Revision(data),
	}
	if exists && bytes.Equal(old, data) {
		resp.Unchanged = true
		writeJSON(w, http.StatusOK, resp)
		return
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(f.path); err == nil {
		mode = info.Mode().Perm()
	}
	if exists {
		if resp.Backup, err = f.backup(old); err != nil {
			log.Printf("sauvegarde de accounts.yaml : %v", err)
			writeError(w, http.StatusInternalServerError, "sauvegarde de l'ancienne version impossible, rien n'a été écrit : "+err.Error())
			return
		}
	}
	if err := writeAtomicPattern(f.path, data, mode, ".accounts-*.tmp"); err != nil {
		log.Printf("écriture de accounts.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "écriture impossible (dossier de configuration en lecture seule ?) : "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
