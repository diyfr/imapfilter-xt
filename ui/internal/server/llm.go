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

	"imapfilter-xt/ui/internal/llmconfig"
)

var llmBackupName = regexp.MustCompile(`^llm-(\d{8}T\d{6}Z)-([0-9a-f]{8})\.yaml$`)

type llmFile struct {
	path string
	mu   sync.Mutex
	now  func() time.Time
}

func newLLMFile(path string) *llmFile {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return &llmFile{path: path, now: time.Now}
}

func (f *llmFile) historyDir() string { return f.path + ".history" }

func (f *llmFile) read() (data []byte, mod time.Time, exists bool, err error) {
	info, err := os.Stat(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if info.Size() > llmconfig.MaxFileSize {
		return nil, time.Time{}, true, fmt.Errorf("le fichier dépasse %d Mo", llmconfig.MaxFileSize>>20)
	}
	data, err = os.ReadFile(f.path)
	return data, info.ModTime(), true, err
}

type llmState struct {
	Available       bool              `json:"available"`
	Reason          string            `json:"reason,omitempty"`
	File            string            `json:"file"`
	Exists          bool              `json:"exists"`
	Writable        bool              `json:"writable"`
	Revision        string            `json:"revision"`
	ModTime         string            `json:"mod_time,omitempty"`
	Doc             any               `json:"doc"`
	ParseError      string            `json:"parse_error,omitempty"`
	Issues          []llmconfig.Issue `json:"issues"`
	Warnings        []llmconfig.Issue `json:"warnings"`
	YAML            string            `json:"yaml"`
	HasYAMLComments bool              `json:"has_yaml_comments"`
}

func llmStateFromBytes(data []byte) llmState {
	st := llmState{
		Issues:          []llmconfig.Issue{},
		Warnings:        []llmconfig.Issue{},
		YAML:            "",
		HasYAMLComments: llmconfig.HasYAMLComments(data),
	}
	doc, err := llmconfig.Parse(data)
	if err != nil {
		st.ParseError = err.Error()
		return st
	}
	st.Doc = llmconfig.Sanitize(doc)
	st.Issues = llmconfig.Validate(doc)
	if len(st.Issues) == 0 {
		st.Warnings = llmconfig.Warnings(doc)
		serialized, err := llmconfig.Emit(doc)
		if err != nil {
			st.Issues = []llmconfig.Issue{{Path: "configuration", Message: err.Error()}}
			st.YAML = ""
		} else {
			st.YAML = string(serialized)
		}
	}
	return st
}

func (s *Server) llmAvailable(w http.ResponseWriter) bool {
	if s.llm == nil {
		writeJSON(w, http.StatusOK, llmState{
			Reason:  "éditeur désactivé : MAILFILTER_LLM n'est pas défini",
			Doc:     llmconfig.Empty(),
			Issues:  []llmconfig.Issue{},
			Warnings: []llmconfig.Issue{},
		})
		return false
	}
	dir := filepath.Dir(s.llm.path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		writeJSON(w, http.StatusOK, llmState{
			File:    filepath.Base(s.llm.path),
			Reason:  "dossier de configuration introuvable (le volume de configuration est-il monté ?)",
			Doc:     llmconfig.Empty(),
			Issues:  []llmconfig.Issue{},
			Warnings: []llmconfig.Issue{},
		})
		return false
	}
	return true
}

func (s *Server) getLLM(w http.ResponseWriter, r *http.Request) {
	if !s.llmAvailable(w) {
		return
	}
	data, mod, exists, err := s.llm.read()
	if err != nil {
		log.Printf("lecture de llm.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "lecture de llm.yaml impossible : "+err.Error())
		return
	}
	st := llmStateFromBytes(data)
	if !exists {
		st.Doc = llmconfig.Empty()
		st.Revision = "absent"
	} else {
		st.Revision = llmconfig.Revision(data)
		st.ModTime = mod.UTC().Format(time.RFC3339)
	}
	st.Available, st.Exists, st.File = true, exists, filepath.Base(s.llm.path)
	st.Writable = dirWritable(filepath.Dir(s.llm.path))
	writeJSON(w, http.StatusOK, st)
}

type llmValidateRequest struct {
	Doc any `json:"doc"`
}

type llmValidateResponse struct {
	OK       bool              `json:"ok"`
	Issues   []llmconfig.Issue `json:"issues"`
	Warnings []llmconfig.Issue `json:"warnings"`
	YAML     string            `json:"yaml,omitempty"`
}

func (s *Server) validateLLM(w http.ResponseWriter, r *http.Request) {
	if s.llm == nil {
		writeError(w, http.StatusNotFound, "éditeur LLM désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req llmValidateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := llmconfig.Normalize(req.Doc)
	resp := llmValidateResponse{
		Issues:   llmconfig.Validate(doc),
		Warnings: []llmconfig.Issue{},
	}
	if len(resp.Issues) == 0 {
		resp.OK = true
		resp.Warnings = llmconfig.Warnings(doc)
		data, err := llmconfig.Emit(doc)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		resp.YAML = string(data)
	}
	if resp.Issues == nil {
		resp.Issues = []llmconfig.Issue{}
	}
	writeJSON(w, http.StatusOK, resp)
}

type llmSaveRequest struct {
	Doc      any    `json:"doc"`
	Revision string `json:"revision"`
}

type llmSaveResponse struct {
	Revision  string `json:"revision"`
	SavedAt   string `json:"saved_at"`
	Unchanged bool   `json:"unchanged,omitempty"`
	Backup    string `json:"backup,omitempty"`
	YAML      string `json:"yaml"`
}

func (f *llmFile) backups() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(f.historyDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []os.DirEntry
	for _, entry := range entries {
		if !entry.IsDir() && llmBackupName.MatchString(entry.Name()) {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() > out[j].Name() })
	return out, nil
}

func (f *llmFile) backup(old []byte) (string, error) {
	if err := os.MkdirAll(f.historyDir(), 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("llm-%s-%s.yaml", f.now().UTC().Format("20060102T150405Z"), llmconfig.Revision(old)[:8])
	if err := writeAtomicPattern(filepath.Join(f.historyDir(), name), old, 0o644, ".llm-*.tmp"); err != nil {
		return "", err
	}
	entries, err := f.backups()
	if err != nil {
		log.Printf("lecture de l'historique llm.yaml : %v", err)
		return name, nil
	}
	if len(entries) > keepBackups {
		for _, entry := range entries[keepBackups:] {
			if err := os.Remove(filepath.Join(f.historyDir(), entry.Name())); err != nil {
				log.Printf("suppression d'une ancienne sauvegarde llm.yaml : %v", err)
			}
		}
	}
	return name, nil
}

func (s *Server) saveLLM(w http.ResponseWriter, r *http.Request) {
	if s.llm == nil {
		writeError(w, http.StatusNotFound, "éditeur LLM désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req llmSaveRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := llmconfig.Normalize(req.Doc)
	if issues := llmconfig.Validate(doc); len(issues) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "configuration LLM invalide", "issues": issues})
		return
	}
	data, err := llmconfig.Emit(doc)
	if err != nil {
		log.Printf("sérialisation de llm.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "sérialisation impossible : "+err.Error())
		return
	}

	f := s.llm
	f.mu.Lock()
	defer f.mu.Unlock()
	old, _, exists, err := f.read()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lecture de llm.yaml impossible : "+err.Error())
		return
	}
	current := "absent"
	if exists {
		current = llmconfig.Revision(old)
	}
	if req.Revision != current {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":            "llm.yaml a été modifié depuis son chargement",
			"current_revision": current,
		})
		return
	}
	resp := llmSaveResponse{
		YAML:     string(data),
		SavedAt:  f.now().UTC().Format(time.RFC3339),
		Revision: llmconfig.Revision(data),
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
			log.Printf("sauvegarde de llm.yaml : %v", err)
			writeError(w, http.StatusInternalServerError, "sauvegarde de l'ancienne version impossible, rien n'a été écrit : "+err.Error())
			return
		}
	}
	if err := writeAtomicPattern(f.path, data, mode, ".llm-*.tmp"); err != nil {
		log.Printf("écriture de llm.yaml : %v", err)
		writeError(w, http.StatusInternalServerError, "écriture impossible (dossier de configuration en lecture seule ?) : "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
