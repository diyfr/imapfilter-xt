package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"imapfilter-xt/ui/internal/store"
)

func newAuthServer(t *testing.T, mutate func(*Config)) *Server {
	t.Helper()
	u, _ := url.Parse("https://mail.example.org")
	cfg := Config{PublicURL: u, Login: testLogin, Password: testPassword, Auth: AuthPassword, SessionSecret: "0123456789abcdef-secret"}
	if mutate != nil {
		mutate(&cfg)
	}
	st := store.New(filepath.Join(t.TempDir(), "absent.sqlite3"))
	t.Cleanup(func() { st.Close() })
	return New(cfg, st, testStatic())
}

func req(s *Server, method, target string, mod func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = "192.0.2.10:4000"
	if mod != nil {
		mod(r)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) {
		if c != nil {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
}

// passwordLoginReq poste un identifiant et un mot de passe comme le fait login.js.
func passwordLogin(t *testing.T, s *Server, login, password string, mod func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, s, "POST", "/auth/login", map[string]string{"login": login, "password": password}, func(r *http.Request) {
		r.Header.Del("Authorization")
		r.RemoteAddr = "192.0.2.10:4000"
		if mod != nil {
			mod(r)
		}
	})
}

func TestPasswordModeGuardsEverything(t *testing.T) {
	s := newAuthServer(t, nil)

	if rec := req(s, "GET", "/healthz", nil); rec.Code != 200 {
		t.Fatalf("healthz : %d", rec.Code)
	}
	for _, p := range []string{"/login.html", "/login.js", "/lib.js", "/style.css"} {
		if rec := req(s, "GET", p, nil); rec.Code != 200 {
			t.Errorf("%s doit être public : %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/", "/app.js", "/rules.js"} {
		rec := req(s, "GET", p, nil)
		if rec.Code != 302 || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("%s sans session : %d %s", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/api/session", "/api/decisions", "/api/summary", "/api/rules"} {
		rec := req(s, "GET", p, nil)
		if rec.Code != 401 || rec.Header().Get("X-Auth-Mode") != "password" || rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s sans session : %d %v", p, rec.Code, rec.Header())
		}
	}
	// Les identifiants Basic ne sont pas acceptés dans ce mode.
	rec := req(s, "GET", "/api/session", func(r *http.Request) { r.SetBasicAuth(testLogin, testPassword) })
	if rec.Code != 401 {
		t.Fatalf("Basic doit être ignoré : %d", rec.Code)
	}
	if rec := req(s, "GET", "/auth/login", nil); rec.Code != 302 || rec.Header().Get("Location") != "/login.html" {
		t.Fatalf("entrée de connexion : %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := req(s, "GET", "/auth/callback", nil); rec.Code != 404 && rec.Code != 405 {
		t.Fatalf("callback OIDC absent hors mode oidc : %d", rec.Code)
	}
}

func TestPasswordLoginSessionLifecycle(t *testing.T) {
	s := newAuthServer(t, nil)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }

	rec := passwordLogin(t, s, testLogin, testPassword, nil)
	if rec.Code != 200 {
		t.Fatalf("connexion : %d %s", rec.Code, rec.Body.String())
	}
	c := cookieOf(rec, "__Host-"+sessionCookie)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.MaxAge != int(defaultSession.Seconds()) {
		t.Fatalf("cookie de session : %+v", c)
	}

	// avec la session : l'API, les pages et l'identité de l'utilisateur
	rec = req(s, "GET", "/api/session", withCookie(c))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"user":"admin"`) || !strings.Contains(rec.Body.String(), `"can_logout":true`) {
		t.Fatalf("session : %d %s", rec.Code, rec.Body.String())
	}
	if rec := req(s, "GET", "/", withCookie(c)); rec.Code != 200 {
		t.Fatalf("page avec session : %d", rec.Code)
	}
	if rec := req(s, "GET", "/auth/login", withCookie(c)); rec.Code != 302 || rec.Header().Get("Location") != "/" {
		t.Fatalf("déjà connecté : %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// cookie falsifié, tronqué, ou signé pour un autre usage
	tampered := &http.Cookie{Name: c.Name, Value: strings.Replace(c.Value, c.Value[:4], "AAAA", 1)}
	for name, bad := range map[string]*http.Cookie{"falsifié": tampered, "sans signature": {Name: c.Name, Value: strings.Split(c.Value, ".")[0]}, "vide": {Name: c.Name, Value: ""}} {
		if rec := req(s, "GET", "/api/session", withCookie(bad)); rec.Code != 401 {
			t.Errorf("cookie %s accepté : %d", name, rec.Code)
		}
	}
	flowTok := s.signer.encode("flow", flow{State: "x", Exp: base.Add(time.Hour).Unix()})
	if rec := req(s, "GET", "/api/session", withCookie(&http.Cookie{Name: c.Name, Value: flowTok})); rec.Code != 401 {
		t.Fatalf("un jeton d'un autre usage ne doit pas valoir session : %d", rec.Code)
	}

	// expiration
	s.now = func() time.Time { return base.Add(defaultSession + time.Second) }
	if rec := req(s, "GET", "/api/session", withCookie(c)); rec.Code != 401 {
		t.Fatalf("session expirée : %d", rec.Code)
	}
	s.now = func() time.Time { return base }

	// déconnexion : exige l'en-tête anti-CSRF, expire le cookie
	rec = send(t, s, "POST", "/auth/logout", map[string]any{}, func(r *http.Request) { r.Header.Del(writeHeaderName) })
	if rec.Code != 403 {
		t.Fatalf("déconnexion sans en-tête : %d", rec.Code)
	}
	rec = send(t, s, "POST", "/auth/logout", map[string]any{}, withCookie(c))
	if out := cookieOf(rec, c.Name); rec.Code != 204 || out == nil || out.MaxAge >= 0 {
		t.Fatalf("déconnexion : %d %+v", rec.Code, out)
	}
}

func TestPasswordLoginRejections(t *testing.T) {
	s := newAuthServer(t, nil)
	for name, tc := range map[string]struct {
		login, password string
		mod             func(*http.Request)
		code            int
	}{
		"mauvais mot de passe": {testLogin, "x", nil, 401},
		"mauvais identifiant":  {"autre", testPassword, nil, 401},
		"vide":                 {"", "", nil, 401},
		"sans en-tête":         {testLogin, testPassword, func(r *http.Request) { r.Header.Del(writeHeaderName) }, 403},
		"origine étrangère":    {testLogin, testPassword, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		"mauvais contenu":      {testLogin, testPassword, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
	} {
		rec := passwordLogin(t, s, tc.login, tc.password, tc.mod)
		if rec.Code != tc.code || cookieOf(rec, "__Host-"+sessionCookie) != nil {
			t.Errorf("%s : %d (cookie=%v)", name, rec.Code, cookieOf(rec, "__Host-"+sessionCookie))
		}
	}
	if rec := req(s, "POST", "/auth/login", nil); rec.Code != 403 {
		t.Fatalf("POST sans en-tête : %d", rec.Code)
	}
}

func TestPasswordLoginIsRateLimitedPerClient(t *testing.T) {
	s := newAuthServer(t, nil)
	from := func(forwarded string) func(*http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr = "10.1.2.3:5555" // le proxy
			r.Header.Set("X-Forwarded-For", forwarded)
		}
	}
	for i := 0; i < maxFailures; i++ {
		if rec := passwordLogin(t, s, testLogin, "mauvais", from("203.0.113.9")); rec.Code != 401 {
			t.Fatalf("tentative %d : %d", i, rec.Code)
		}
	}
	if rec := passwordLogin(t, s, testLogin, testPassword, from("203.0.113.9")); rec.Code != 429 {
		t.Fatalf("le client fautif doit être bloqué : %d", rec.Code)
	}
	// un autre client derrière le même proxy n'est pas touché
	if rec := passwordLogin(t, s, testLogin, testPassword, from("203.0.113.77")); rec.Code != 200 {
		t.Fatalf("autre client : %d", rec.Code)
	}
	// un en-tête forgé par le client (ajouté à gauche par lui) ne lui permet pas d'échapper au blocage
	if rec := passwordLogin(t, s, testLogin, testPassword, from("198.51.100.1, 203.0.113.9")); rec.Code != 429 {
		t.Fatalf("X-Forwarded-For forgé : %d", rec.Code)
	}
}

func TestPasswordChangeInvalidatesSessions(t *testing.T) {
	a := newAuthServer(t, nil)
	rec := passwordLogin(t, a, testLogin, testPassword, nil)
	c := cookieOf(rec, "__Host-"+sessionCookie)

	same := newAuthServer(t, nil)
	if rec := req(same, "GET", "/api/session", withCookie(c)); rec.Code != 200 {
		t.Fatalf("même secret et mêmes identifiants : la session survit à un redémarrage : %d", rec.Code)
	}
	changed := newAuthServer(t, func(c *Config) { c.Password = "un-autre-mot-de-passe" })
	if rec := req(changed, "GET", "/api/session", withCookie(c)); rec.Code != 401 {
		t.Fatalf("changer le mot de passe doit invalider les sessions : %d", rec.Code)
	}
	other := newAuthServer(t, func(c *Config) { c.SessionSecret = "another-secret-0123456789" })
	if rec := req(other, "GET", "/api/session", withCookie(c)); rec.Code != 401 {
		t.Fatalf("autre secret : %d", rec.Code)
	}
	random := newAuthServer(t, func(c *Config) { c.SessionSecret = "" })
	if rec := req(random, "GET", "/api/session", withCookie(c)); rec.Code != 401 {
		t.Fatalf("secret aléatoire : %d", rec.Code)
	}
}

func TestSessionWritesNeedTheAntiCSRFHeader(t *testing.T) {
	dir := t.TempDir()
	s := newAuthServer(t, func(c *Config) { c.RulesPath = filepath.Join(dir, "rules.yaml") })
	c := cookieOf(passwordLogin(t, s, testLogin, testPassword, nil), "__Host-"+sessionCookie)
	body := map[string]any{"doc": docOf(rule("a", "F")), "revision": "absent"}

	withSession := func(del bool) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Del("Authorization")
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
			if del {
				r.Header.Del(writeHeaderName)
			}
		}
	}
	if rec := send(t, s, "PUT", "/api/rules", body, withSession(true)); rec.Code != 403 {
		t.Fatalf("écriture avec cookie sans en-tête : %d", rec.Code)
	}
	foreign := func(r *http.Request) { withSession(false)(r); r.Header.Set("Origin", "https://evil.example") }
	if rec := send(t, s, "PUT", "/api/rules", body, foreign); rec.Code != 403 {
		t.Fatalf("écriture depuis une autre origine : %d", rec.Code)
	}
	if rec := send(t, s, "PUT", "/api/rules", body, withSession(false)); rec.Code != 200 {
		t.Fatalf("écriture légitime : %d %s", rec.Code, rec.Body.String())
	}
}

func TestSecureCookiesOnlyOverHTTPS(t *testing.T) {
	s := newAuthServer(t, func(c *Config) { c.PublicURL, _ = url.Parse("http://localhost:8080") })
	rec := passwordLogin(t, s, testLogin, testPassword, func(r *http.Request) { r.Header.Set("Origin", "http://localhost:8080") })
	c := cookieOf(rec, sessionCookie)
	if rec.Code != 200 || c == nil || c.Secure || !c.HttpOnly {
		t.Fatalf("en http local : %d %+v", rec.Code, c)
	}
}

func TestClientIP(t *testing.T) {
	s := newAuthServer(t, nil)
	cases := []struct {
		name, remote, xff, want string
	}{
		{"connexion directe", "203.0.113.5:1000", "", "203.0.113.5"},
		{"en-tête ignoré hors proxy de confiance", "203.0.113.5:1000", "1.2.3.4", "203.0.113.5"},
		{"proxy de confiance", "10.0.0.2:1000", "198.51.100.8", "198.51.100.8"},
		{"chaîne de proxys", "10.0.0.2:1000", "198.51.100.8, 172.16.0.3", "198.51.100.8"},
		{"client qui forge la gauche", "10.0.0.2:1000", "1.1.1.1, 198.51.100.8", "198.51.100.8"},
		{"en-tête absent", "10.0.0.2:1000", "", "10.0.0.2"},
		{"en-tête invalide", "10.0.0.2:1000", "n'importe quoi", "10.0.0.2"},
		{"IPv6 local", "[::1]:1000", "2001:db8::7", "2001:db8::7"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%s : %s au lieu de %s", c.name, got, c.want)
		}
	}

	nets, err := ParseProxies("192.0.2.0/24, 203.0.113.5, 2001:db8::1")
	if err != nil || len(nets) != 3 {
		t.Fatalf("ParseProxies : %v %v", nets, err)
	}
	custom := newAuthServer(t, func(c *Config) { c.TrustedProxies = nets })
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.2:1"
	r.Header.Set("X-Forwarded-For", "9.9.9.9")
	if got := custom.clientIP(r); got != "10.0.0.2" {
		t.Fatalf("la liste explicite remplace la liste par défaut : %s", got)
	}
	if _, err := ParseProxies("pas-une-ip"); err == nil {
		t.Fatal("adresse invalide acceptée")
	}
}

func TestConfigFromEnvAuthModes(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	base := map[string]string{"MAILFILTER_UI_URL": "https://mail.example.org"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	good := []map[string]string{
		{"MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b"},
		{"MAILFILTER_UI_AUTH": "password", "MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b", "MAILFILTER_UI_SESSION_TTL": "8h", "MAILFILTER_UI_SESSION_SECRET": "0123456789abcdef", "MAILFILTER_UI_TRUSTED_PROXIES": "10.0.0.0/8"},
		{"MAILFILTER_UI_AUTH": "oidc", "MAILFILTER_UI_OIDC_ISSUER": "https://id.example.org", "MAILFILTER_UI_OIDC_CLIENT_ID": "ifxt"},
		{"MAILFILTER_UI_AUTH": "OIDC", "MAILFILTER_UI_OIDC_ISSUER": "http://localhost:1411", "MAILFILTER_UI_OIDC_CLIENT_ID": "ifxt", "MAILFILTER_UI_OIDC_ALLOWED_USERS": "a@x.fr, bob", "MAILFILTER_UI_OIDC_ALLOWED_GROUPS": "admins"},
	}
	for i, extra := range good {
		if _, err := ConfigFromEnv(env(with(extra))); err != nil {
			t.Errorf("config valide %d refusée : %v", i, err)
		}
	}
	cfg, _ := ConfigFromEnv(env(with(good[3])))
	if cfg.Auth != AuthOIDC || len(cfg.OIDC.AllowedUsers) != 2 || cfg.OIDC.AllowedUsers[1] != "bob" || cfg.OIDC.AllowedGroups[0] != "admins" {
		t.Fatalf("OIDC lu de travers : %+v", cfg.OIDC)
	}
	bad := map[string]map[string]string{
		"mode inconnu":                 {"MAILFILTER_UI_AUTH": "ldap", "MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b"},
		"password sans mot de passe":   {"MAILFILTER_UI_AUTH": "password", "MAILFILTER_UI_LOGIN": "a"},
		"oidc sans émetteur":           {"MAILFILTER_UI_AUTH": "oidc", "MAILFILTER_UI_OIDC_CLIENT_ID": "x"},
		"oidc sans client":             {"MAILFILTER_UI_AUTH": "oidc", "MAILFILTER_UI_OIDC_ISSUER": "https://id.example.org"},
		"oidc en http distant":         {"MAILFILTER_UI_AUTH": "oidc", "MAILFILTER_UI_OIDC_ISSUER": "http://id.example.org", "MAILFILTER_UI_OIDC_CLIENT_ID": "x"},
		"secret trop court":            {"MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b", "MAILFILTER_UI_SESSION_SECRET": "court"},
		"durée de session trop courte": {"MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b", "MAILFILTER_UI_SESSION_TTL": "10s"},
		"durée invalide":               {"MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b", "MAILFILTER_UI_SESSION_TTL": "longtemps"},
		"proxys invalides":             {"MAILFILTER_UI_LOGIN": "a", "MAILFILTER_UI_PASSWORD": "b", "MAILFILTER_UI_TRUSTED_PROXIES": "x/y"},
	}
	for name, extra := range bad {
		if _, err := ConfigFromEnv(env(with(extra))); err == nil {
			t.Errorf("%s : une erreur est attendue", name)
		}
	}
	// http reste possible pour un réseau interne de confiance, sur demande explicite
	if _, err := ConfigFromEnv(env(with(map[string]string{"MAILFILTER_UI_AUTH": "oidc", "MAILFILTER_UI_OIDC_ISSUER": "http://pocket-id:1411", "MAILFILTER_UI_OIDC_CLIENT_ID": "x", "MAILFILTER_UI_OIDC_ALLOW_HTTP": "true"}))); err != nil {
		t.Errorf("ALLOW_HTTP : %v", err)
	}
}
