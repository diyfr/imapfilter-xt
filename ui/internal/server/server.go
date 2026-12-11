// Package server expose les données du moteur et les éditeurs de configuration (API JSON + pages embarquées).
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"imapfilter-xt/ui/internal/store"
)

// Config regroupe les paramètres du serveur.
type Config struct {
	PublicURL    *url.URL // URL d'accès à l'interface ; son origine est la seule autorisée en CORS
	Login        string
	Password     string
	RulesPath    string // fichier de règles modifiable par l'éditeur ; vide : éditeur désactivé
	LLMPath      string // fichier llm.yaml modifiable par l'éditeur ; vide : éditeur désactivé
	AccountsPath string // fichier accounts.yaml modifiable par l'éditeur ; vide : éditeur désactivé

	Auth           string        // AuthBasic (défaut), AuthPassword ou AuthOIDC
	SessionSecret  string        // clé de signature des sessions ; vide : générée à chaque démarrage
	SessionTTL     time.Duration // durée d'une session (défaut 12 h)
	TrustedProxies []*net.IPNet  // proxys dont X-Forwarded-For est cru (défaut : réseaux privés)
	OIDC           OIDCConfig
}

const (
	queryTimeout   = 15 * time.Second
	csvMaxRows     = 50000
	defaultSession = 12 * time.Hour
)

type Server struct {
	origin   string
	creds    credentials
	limiter  *limiter
	store    *store.Store
	rules    *rulesFile
	llm      *llmFile
	accounts *accountsFile
	handler  http.Handler

	mode      string
	signer    signer
	oidc      *oidcClient
	ttl       time.Duration
	secure    bool
	publicURL *url.URL
	trusted   []*net.IPNet
	loginName string
	password  string
	now       func() time.Time
}

// New assemble le serveur HTTP. web contient les pages statiques à servir à la racine.
func New(cfg Config, st *store.Store, web fs.FS) *Server {
	s := &Server{
		origin:    cfg.PublicURL.Scheme + "://" + cfg.PublicURL.Host,
		creds:     newCredentials(cfg.Login, cfg.Password),
		limiter:   newLimiter(),
		store:     st,
		rules:     newRulesFile(cfg.RulesPath),
		llm:       newLLMFile(cfg.LLMPath),
		accounts:  newAccountsFile(cfg.AccountsPath),
		mode:      cfg.Auth,
		ttl:       cfg.SessionTTL,
		secure:    cfg.PublicURL.Scheme == "https",
		publicURL: cfg.PublicURL,
		trusted:   cfg.TrustedProxies,
		loginName: cfg.Login,
		password:  cfg.Password,
		now:       time.Now,
	}
	if s.mode == "" {
		s.mode = AuthBasic
	}
	if s.ttl <= 0 {
		s.ttl = defaultSession
	}
	if s.trusted == nil {
		s.trusted = defaultTrusted
	}
	secret := cfg.SessionSecret
	if secret == "" {
		secret = randomSecret()
	}
	s.signer = newSigner(secret)
	if s.mode == AuthOIDC {
		s.oidc = newOIDC(cfg.OIDC, func() time.Time { return s.now() })
	}

	api := http.NewServeMux()
	api.HandleFunc("GET /api/session", s.sessionInfo)
	api.HandleFunc("GET /api/facets", s.facets)
	api.HandleFunc("GET /api/decisions", s.decisions)
	api.HandleFunc("GET /api/decisions.csv", s.decisionsCSV)
	api.HandleFunc("GET /api/decisions/{id}", s.decision)
	api.HandleFunc("GET /api/logs", s.logs)
	api.HandleFunc("GET /api/summary", s.summary)
	api.HandleFunc("GET /api/rules", s.getRules)
	api.HandleFunc("PUT /api/rules", s.saveRules)
	api.HandleFunc("POST /api/rules/validate", s.validateRules)
	api.HandleFunc("GET /api/rules/history", s.rulesHistory)
	api.HandleFunc("GET /api/rules/history/{name}", s.rulesHistoryItem)
	api.HandleFunc("GET /api/llm", s.getLLM)
	api.HandleFunc("POST /api/llm/validate", s.validateLLM)
	api.HandleFunc("PUT /api/llm", s.saveLLM)
	api.HandleFunc("GET /api/accounts", s.getAccounts)
	api.HandleFunc("POST /api/accounts/validate", s.validateAccounts)
	api.HandleFunc("PUT /api/accounts", s.saveAccounts)
	api.Handle("GET /", http.FileServerFS(web))

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	if s.mode != AuthBasic {
		root.Handle("/auth/", s.cors(s.authRoutes()))
	}
	root.Handle("/", s.cors(s.protect(api)))
	s.handler = s.securityHeaders(root)
	return s
}

func (s *Server) Handler() http.Handler { return s.handler }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("écriture de la réponse : %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// fail traduit une erreur de la couche de données en réponse HTTP, sans exposer de détail interne.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "base de données indisponible : le moteur n'a pas encore créé la base")
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "introuvable")
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "requête trop longue")
	default:
		log.Printf("erreur de requête : %v", err)
		writeError(w, http.StatusInternalServerError, "erreur interne")
	}
}

func queryContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), queryTimeout)
}

func (s *Server) facets(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := queryContext(r)
	defer cancel()
	out, err := s.store.Facets(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) decisions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := parseDecisionFilter(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := parsePage(q, "processed_at")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := queryContext(r)
	defer cancel()
	out, err := s.store.Decisions(ctx, f, p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) decisionsCSV(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := parseDecisionFilter(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := parsePage(q, "processed_at")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()

	// L'en-tête n'est envoyé qu'au premier octet écrit : une erreur de requête reste donc une vraie erreur HTTP.
	cw := &lazyWriter{w: w}
	if err := s.store.WriteDecisionsCSV(ctx, f, p, csvMaxRows, cw); err != nil {
		if !cw.started {
			fail(w, err)
		} else {
			log.Printf("export CSV interrompu : %v", err)
		}
	}
}

type lazyWriter struct {
	w       http.ResponseWriter
	started bool
}

func (l *lazyWriter) Write(b []byte) (int, error) {
	if !l.started {
		l.started = true
		h := l.w.Header()
		h.Set("Content-Type", "text/csv; charset=utf-8")
		h.Set("Content-Disposition", `attachment; filename="decisions.csv"`)
		l.w.Write([]byte("\xEF\xBB\xBF")) // BOM : Excel lit l'UTF-8
	}
	return l.w.Write(b)
}

func (s *Server) decision(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "identifiant invalide")
		return
	}
	ctx, cancel := queryContext(r)
	defer cancel()
	out, err := s.store.Decision(ctx, id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := parseLogFilter(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := parsePage(q, "created_at")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := queryContext(r)
	defer cancel()
	out, err := s.store.Logs(ctx, f, p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type lastRun struct {
	At      string `json:"at"`
	OK      int    `json:"ok"`
	Failed  int    `json:"failed"`
	Skipped int    `json:"paused"`
}

type summaryResponse struct {
	*store.Summary
	LastRun *lastRun `json:"last_run"`
}

// readLastRun lit le fichier d'état écrit par le moteur à la fin de chaque cycle : « horodatage ok échecs pauses ».
func readLastRun(dir string) *lastRun {
	path := os.Getenv("MAILFILTER_STATUS_FILE")
	if path == "" {
		path = filepath.Join(dir, "last_run")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 4 {
		return nil
	}
	n := make([]int64, 4)
	for i := range n {
		if n[i], err = strconv.ParseInt(fields[i], 10, 64); err != nil {
			return nil
		}
	}
	return &lastRun{At: time.Unix(n[0], 0).UTC().Format(time.RFC3339), OK: int(n[1]), Failed: int(n[2]), Skipped: int(n[3])}
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			writeError(w, http.StatusBadRequest, "days doit être compris entre 1 et 365")
			return
		}
		days = n
	}
	ctx, cancel := queryContext(r)
	defer cancel()
	sum, err := s.store.Summary(ctx, time.Now().AddDate(0, 0, -days))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summaryResponse{Summary: sum, LastRun: readLastRun(s.store.Dir())})
}

// ErrConfig signale une configuration invalide au démarrage.
var ErrConfig = errors.New("configuration invalide")

// ConfigFromEnv lit la configuration. L'URL publique est toujours obligatoire ; le reste dépend du mode
// d'authentification (MAILFILTER_UI_AUTH : basic par défaut, password ou oidc).
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	var cfg Config
	bad := func(format string, args ...any) (Config, error) {
		return cfg, fmt.Errorf("%w : "+format, append([]any{ErrConfig}, args...)...)
	}
	raw := strings.TrimSpace(getenv("MAILFILTER_UI_URL"))
	u, err := url.Parse(raw)
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return bad("MAILFILTER_UI_URL doit être une URL http(s) complète (ex. https://mail.example.org)")
	}
	cfg.PublicURL = u
	cfg.RulesPath = strings.TrimSpace(getenv("MAILFILTER_RULES"))
	cfg.LLMPath = strings.TrimSpace(getenv("MAILFILTER_LLM"))
	cfg.AccountsPath = strings.TrimSpace(getenv("MAILFILTER_ACCOUNTS"))
	cfg.Login = getenv("MAILFILTER_UI_LOGIN")
	cfg.Password = getenv("MAILFILTER_UI_PASSWORD")

	cfg.Auth = strings.ToLower(strings.TrimSpace(getenv("MAILFILTER_UI_AUTH")))
	if cfg.Auth == "" {
		cfg.Auth = AuthBasic
	}
	switch cfg.Auth {
	case AuthBasic, AuthPassword:
		if cfg.Login == "" || cfg.Password == "" {
			return bad("MAILFILTER_UI_LOGIN et MAILFILTER_UI_PASSWORD sont obligatoires en mode %s", cfg.Auth)
		}
	case AuthOIDC:
		cfg.OIDC = OIDCConfig{
			Issuer:        strings.TrimSpace(getenv("MAILFILTER_UI_OIDC_ISSUER")),
			ClientID:      strings.TrimSpace(getenv("MAILFILTER_UI_OIDC_CLIENT_ID")),
			ClientSecret:  getenv("MAILFILTER_UI_OIDC_CLIENT_SECRET"),
			Scopes:        strings.Fields(getenv("MAILFILTER_UI_OIDC_SCOPES")),
			AllowedUsers:  splitList(getenv("MAILFILTER_UI_OIDC_ALLOWED_USERS")),
			AllowedGroups: splitList(getenv("MAILFILTER_UI_OIDC_ALLOWED_GROUPS")),
			AllowHTTP:     getenv("MAILFILTER_UI_OIDC_ALLOW_HTTP") == "true",
		}
		if err := ValidateOIDC(cfg.OIDC); err != nil {
			return bad("%v", err)
		}
	default:
		return bad("MAILFILTER_UI_AUTH doit valoir basic, password ou oidc (reçu %q)", cfg.Auth)
	}

	if secret := getenv("MAILFILTER_UI_SESSION_SECRET"); secret != "" {
		if len(secret) < 16 {
			return bad("MAILFILTER_UI_SESSION_SECRET doit faire au moins 16 caractères")
		}
		cfg.SessionSecret = secret
	}
	if v := strings.TrimSpace(getenv("MAILFILTER_UI_SESSION_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Minute || d > 30*24*time.Hour {
			return bad("MAILFILTER_UI_SESSION_TTL doit être une durée entre 5m et 720h (ex. 12h)")
		}
		cfg.SessionTTL = d
	}
	if v := getenv("MAILFILTER_UI_TRUSTED_PROXIES"); strings.TrimSpace(v) != "" {
		nets, err := ParseProxies(v)
		if err != nil {
			return bad("MAILFILTER_UI_TRUSTED_PROXIES : %v", err)
		}
		cfg.TrustedProxies = nets
	}
	return cfg, nil
}

func splitList(v string) []string {
	var out []string
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
