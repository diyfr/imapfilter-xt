package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"imapfilter-xt/ui/internal/rules"
)

const (
	maxBodySize     = 2 << 20
	keepBackups     = 30
	writeHeaderName = "X-Requested-With"
	writeHeaderVal  = "mailfilter-ui"
)

var backupName = regexp.MustCompile(`^rules-(\d{8}T\d{6}Z)-([0-9a-f]{8})\.yaml$`)

// rulesFile regroupe l'accès au fichier de règles : lecture, sauvegardes datées, écriture atomique.
type rulesFile struct {
	path string
	mu   sync.Mutex // sérialise « lire, comparer la révision, sauvegarder, écrire »
	now  func() time.Time
}

func (f *rulesFile) historyDir() string { return f.path + ".history" }

type rulesState struct {
	Available       bool          `json:"available"`
	Reason          string        `json:"reason,omitempty"`
	File            string        `json:"file"`
	Exists          bool          `json:"exists"`
	Writable        bool          `json:"writable"`
	Revision        string        `json:"revision"`
	ModTime         string        `json:"mod_time,omitempty"`
	Doc             any           `json:"doc"`
	ParseError      string        `json:"parse_error,omitempty"`
	Issues          []rules.Issue `json:"issues"`
	Warnings        []rules.Issue `json:"warnings"`
	YAML            string        `json:"yaml"`
	HasYAMLComments bool          `json:"has_yaml_comments"`
}

func (f *rulesFile) read() (data []byte, mod time.Time, exists bool, err error) {
	info, err := os.Stat(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	if info.Size() > rules.MaxFileSize {
		return nil, time.Time{}, true, fmt.Errorf("le fichier dépasse %d Mo", rules.MaxFileSize>>20)
	}
	data, err = os.ReadFile(f.path)
	return data, info.ModTime(), true, err
}

func dirWritable(dir string) bool {
	tmp, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return false
	}
	tmp.Close()
	os.Remove(tmp.Name())
	return true
}

func (s *Server) knownAccounts(r *http.Request) []string {
	ctx, cancel := queryContext(r)
	defer cancel()
	facets, err := s.store.Facets(ctx)
	if err != nil {
		return nil
	}
	return facets.Accounts
}

// stateFromBytes interprète un contenu de fichier : document, problèmes de validité, avertissements.
func stateFromBytes(data []byte, accounts []string) rulesState {
	st := rulesState{Issues: []rules.Issue{}, Warnings: []rules.Issue{}, YAML: string(data), HasYAMLComments: rules.HasYAMLComments(data)}
	doc, err := rules.Parse(data)
	if err != nil {
		st.ParseError = err.Error()
		return st
	}
	st.Doc = doc
	if issues := rules.Validate(doc); len(issues) > 0 {
		st.Issues = issues
	} else {
		st.Warnings = append(st.Warnings, rules.Warnings(doc, accounts)...)
	}
	return st
}

func (s *Server) rulesAvailable(w http.ResponseWriter) bool {
	if s.rules == nil {
		writeJSON(w, http.StatusOK, rulesState{Reason: "éditeur désactivé : MAILFILTER_RULES n'est pas défini",
			Issues: []rules.Issue{}, Warnings: []rules.Issue{}})
		return false
	}
	if info, err := os.Stat(filepath.Dir(s.rules.path)); err != nil || !info.IsDir() {
		writeJSON(w, http.StatusOK, rulesState{File: filepath.Base(s.rules.path),
			Reason: "dossier de configuration introuvable (le volume de configuration est-il monté ?)",
			Issues: []rules.Issue{}, Warnings: []rules.Issue{}})
		return false
	}
	return true
}

func (s *Server) getRules(w http.ResponseWriter, r *http.Request) {
	if !s.rulesAvailable(w) {
		return
	}
	data, mod, exists, err := s.rules.read()
	if err != nil {
		log.Printf("lecture des règles : %v", err)
		writeError(w, http.StatusInternalServerError, "lecture du fichier de règles impossible : "+err.Error())
		return
	}
	st := stateFromBytes(data, s.knownAccounts(r))
	if !exists {
		st.Doc = rules.Empty()
		st.Revision = "absent"
	} else {
		st.Revision = rules.Revision(data)
		st.ModTime = mod.UTC().Format(time.RFC3339)
	}
	st.Available, st.Exists, st.File = true, exists, filepath.Base(s.rules.path)
	st.Writable = dirWritable(filepath.Dir(s.rules.path))
	writeJSON(w, http.StatusOK, st)
}

// requireWrite protège les écritures contre les requêtes inter-sites : en-tête personnalisé (impossible à
// poser sans autorisation CORS) et corps JSON. L'origine est déjà contrôlée par le middleware CORS.
func requireWrite(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get(writeHeaderName) != writeHeaderVal {
		writeError(w, http.StatusForbidden, "en-tête "+writeHeaderName+" manquant")
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type application/json requis")
		return false
	}
	return true
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodySize))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "corps de requête trop volumineux")
		} else {
			writeError(w, http.StatusBadRequest, "JSON invalide : "+err.Error())
		}
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "JSON invalide : contenu après la valeur")
		return false
	}
	return true
}

type validateRequest struct {
	Doc any `json:"doc"`
}

type validateResponse struct {
	OK       bool          `json:"ok"`
	Issues   []rules.Issue `json:"issues"`
	Warnings []rules.Issue `json:"warnings"`
	YAML     string        `json:"yaml,omitempty"`
}

func (s *Server) validateRules(w http.ResponseWriter, r *http.Request) {
	if s.rules == nil {
		writeError(w, http.StatusNotFound, "éditeur désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req validateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := rules.Normalize(req.Doc)
	resp := validateResponse{Issues: rules.Validate(doc), Warnings: []rules.Issue{}}
	if resp.Issues == nil {
		resp.Issues = []rules.Issue{}
	}
	if len(resp.Issues) == 0 {
		resp.OK = true
		resp.Warnings = rules.Warnings(doc, s.knownAccounts(r))
		data, err := rules.Emit(doc)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		resp.YAML = string(data)
	}
	if resp.Warnings == nil {
		resp.Warnings = []rules.Issue{}
	}
	writeJSON(w, http.StatusOK, resp)
}

type saveRequest struct {
	Doc      any    `json:"doc"`
	Revision string `json:"revision"`
}

type saveResponse struct {
	Revision  string `json:"revision"`
	SavedAt   string `json:"saved_at"`
	Unchanged bool   `json:"unchanged,omitempty"`
	Backup    string `json:"backup,omitempty"`
	YAML      string `json:"yaml"`
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	return writeAtomicPattern(path, data, mode, ".rules-*.tmp")
}

func writeAtomicPattern(path string, data []byte, mode os.FileMode, pattern string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func (f *rulesFile) backups() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(f.historyDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() && backupName.MatchString(e.Name()) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() > out[j].Name() }) // les plus récentes d'abord
	return out, nil
}

func (f *rulesFile) backup(old []byte) (string, error) {
	if err := os.MkdirAll(f.historyDir(), 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("rules-%s-%s.yaml", f.now().UTC().Format("20060102T150405Z"), rules.Revision(old)[:8])
	if err := writeAtomic(filepath.Join(f.historyDir(), name), old, 0o644); err != nil {
		return "", err
	}
	if all, err := f.backups(); err == nil && len(all) > keepBackups {
		for _, e := range all[keepBackups:] {
			os.Remove(filepath.Join(f.historyDir(), e.Name()))
		}
	}
	return name, nil
}

func (s *Server) saveRules(w http.ResponseWriter, r *http.Request) {
	if s.rules == nil {
		writeError(w, http.StatusNotFound, "éditeur désactivé")
		return
	}
	if !requireWrite(w, r) {
		return
	}
	var req saveRequest
	if !decodeBody(w, r, &req) {
		return
	}
	doc := rules.Normalize(req.Doc)
	if issues := rules.Validate(doc); len(issues) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "règles invalides", "issues": issues})
		return
	}
	data, err := rules.Emit(doc)
	if err == nil {
		err = rules.RoundTrips(data)
	}
	if err != nil {
		log.Printf("sérialisation des règles : %v", err)
		writeError(w, http.StatusInternalServerError, "sérialisation impossible : "+err.Error())
		return
	}

	f := s.rules
	f.mu.Lock()
	defer f.mu.Unlock()

	old, _, exists, err := f.read()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lecture du fichier de règles impossible : "+err.Error())
		return
	}
	current := "absent"
	if exists {
		current = rules.Revision(old)
	}
	if req.Revision != current {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":            "le fichier de règles a été modifié depuis son chargement",
			"current_revision": current,
		})
		return
	}
	resp := saveResponse{YAML: string(data), SavedAt: f.now().UTC().Format(time.RFC3339), Revision: rules.Revision(data)}
	if exists && string(old) == string(data) {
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
			log.Printf("sauvegarde des règles : %v", err)
			writeError(w, http.StatusInternalServerError, "sauvegarde de l'ancienne version impossible, rien n'a été écrit : "+err.Error())
			return
		}
	}
	if err := writeAtomic(f.path, data, mode); err != nil {
		log.Printf("écriture des règles : %v", err)
		writeError(w, http.StatusInternalServerError, "écriture impossible (dossier de configuration en lecture seule ?) : "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type historyItem struct {
	Name string `json:"name"`
	At   string `json:"at"`
	Size int64  `json:"size"`
}

func (s *Server) rulesHistory(w http.ResponseWriter, r *http.Request) {
	items := []historyItem{}
	if s.rules == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	entries, err := s.rules.backups()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lecture de l'historique impossible")
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		t, _ := time.Parse("20060102T150405Z", backupName.FindStringSubmatch(e.Name())[1])
		items = append(items, historyItem{Name: e.Name(), At: t.UTC().Format(time.RFC3339), Size: info.Size()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) rulesHistoryItem(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.rules == nil || !backupName.MatchString(name) {
		writeError(w, http.StatusNotFound, "version introuvable")
		return
	}
	data, err := os.ReadFile(filepath.Join(s.rules.historyDir(), name))
	if err != nil {
		writeError(w, http.StatusNotFound, "version introuvable")
		return
	}
	st := stateFromBytes(data, nil)
	st.Available, st.Exists = true, true
	st.Revision = rules.Revision(data)
	writeJSON(w, http.StatusOK, st)
}

func newRulesFile(path string) *rulesFile {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return &rulesFile{path: path, now: time.Now}
}
