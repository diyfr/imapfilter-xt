package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Modes d'authentification (MAILFILTER_UI_AUTH).
const (
	AuthBasic    = "basic"    // HTTP Basic : fenêtre native du navigateur, identifiants à chaque requête
	AuthPassword = "password" // page de connexion + cookie de session signé
	AuthOIDC     = "oidc"     // OpenID Connect (Pocket ID, Keycloak, Authelia…) + cookie de session signé
)

const (
	sessionCookie = "ifxt_session"
	flowCookie    = "ifxt_oidc"
	loginPath     = "/auth/login"
)

type ctxKey struct{}

func withUser(r *http.Request, user string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ctxKey{}, user))
}

func userOf(r *http.Request) string {
	u, _ := r.Context().Value(ctxKey{}).(string)
	return u
}

/* ---------- jetons signés (cookies sans état) ---------- */

// signer produit des jetons « charge utile JSON + HMAC-SHA256 ». Une clé distincte est dérivée par usage,
// pour qu'un jeton d'un type ne soit jamais accepté pour un autre.
type signer struct{ master []byte }

func newSigner(secret string) signer {
	sum := sha256.Sum256([]byte(secret))
	return signer{master: sum[:]}
}

func (g signer) mac(purpose, data string) []byte {
	k := hmac.New(sha256.New, g.master)
	k.Write([]byte(purpose))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(data))
	return m.Sum(nil)
}

func (g signer) encode(purpose string, v any) string {
	raw, _ := json.Marshal(v)
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + base64.RawURLEncoding.EncodeToString(g.mac(purpose, body))
}

func (g signer) decode(purpose, token string, v any) bool {
	body, sig, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	want, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(want, g.mac(purpose, body)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(raw, v) == nil
}

type session struct {
	User string `json:"u"`
	Sub  string `json:"s,omitempty"`
	Exp  int64  `json:"e"`
}

type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Exp      int64  `json:"e"`
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // pas d'entropie : on ne peut rien signer de sûr
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

/* ---------- cookies ---------- */

// Derrière HTTPS, les cookies portent le préfixe __Host- (obligatoirement Secure, Path=/, sans Domain).
func (s *Server) cookieName(base string) string {
	if s.secure {
		return "__Host-" + base
	}
	return base
}

func (s *Server) setCookie(w http.ResponseWriter, base, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(base), Value: value, Path: "/", MaxAge: int(maxAge.Seconds()),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, base string) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(base), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
	})
}

// sessionPurpose lie la session aux identifiants en mode « password » : changer le mot de passe
// invalide toutes les sessions ouvertes.
func (s *Server) sessionPurpose() string {
	if s.mode == AuthPassword {
		sum := sha256.Sum256([]byte(s.loginName + "\x00" + s.password))
		return "session:" + hex.EncodeToString(sum[:8])
	}
	return "session"
}

func (s *Server) issueSession(w http.ResponseWriter, user, sub string) {
	sess := session{User: user, Sub: sub, Exp: s.now().Add(s.ttl).Unix()}
	s.setCookie(w, sessionCookie, s.signer.encode(s.sessionPurpose(), sess), s.ttl)
}

func (s *Server) readSession(r *http.Request) (session, bool) {
	c, err := r.Cookie(s.cookieName(sessionCookie))
	if err != nil {
		return session{}, false
	}
	var sess session
	if !s.signer.decode(s.sessionPurpose(), c.Value, &sess) || sess.Exp <= s.now().Unix() || sess.User == "" {
		return session{}, false
	}
	return sess, true
}

/* ---------- garde d'accès ---------- */

func (s *Server) protect(next http.Handler) http.Handler {
	if s.mode == AuthBasic {
		return s.basicAuth(next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublicAsset(r, s.mode) {
			next.ServeHTTP(w, r)
			return
		}
		if sess, ok := s.readSession(r); ok {
			next.ServeHTTP(w, withUser(r, sess.User))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			w.Header().Set("X-Auth-Mode", s.mode)
			writeError(w, http.StatusUnauthorized, "authentification requise")
			return
		}
		http.Redirect(w, r, loginPath, http.StatusFound)
	})
}

// La page de connexion et ses ressources doivent être lisibles sans session ; en mode OIDC, seule la feuille de
// style (pages d'erreur et de déconnexion servies par le serveur) l'est.
func isPublicAsset(r *http.Request, mode string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.URL.Path {
	case "/style.css":
		return true
	case "/login.html", "/login.js", "/lib.js":
		return mode == AuthPassword
	}
	return false
}

func (s *Server) authRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+loginPath, s.authLogin)
	mux.HandleFunc("POST /auth/logout", s.authLogout)
	if s.mode == AuthPassword {
		mux.HandleFunc("POST "+loginPath, s.passwordLogin)
	}
	if s.mode == AuthOIDC {
		mux.HandleFunc("GET /auth/callback", s.oidcCallback)
		mux.HandleFunc("GET /auth/logged-out", s.loggedOut)
	}
	return mux
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readSession(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if s.mode == AuthOIDC {
		s.oidcLogin(w, r)
		return
	}
	http.Redirect(w, r, "/login.html", http.StatusFound)
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if !requireWrite(w, r) {
		return
	}
	s.clearCookie(w, sessionCookie)
	w.WriteHeader(http.StatusNoContent)
}

type loginRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	if !requireWrite(w, r) {
		return
	}
	ip := s.clientIP(r)
	if s.limiter.blocked(ip) {
		w.Header().Set("Retry-After", "300")
		writeError(w, http.StatusTooManyRequests, "trop d'échecs de connexion, réessayez dans quelques minutes")
		return
	}
	var req loginRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if !s.creds.check(req.Login, req.Password) {
		s.limiter.fail(ip)
		time.Sleep(failureDelay)
		writeError(w, http.StatusUnauthorized, "identifiant ou mot de passe incorrect")
		return
	}
	s.limiter.reset(ip)
	s.issueSession(w, req.Login, "")
	writeJSON(w, http.StatusOK, map[string]string{"user": req.Login})
}

// sessionInfo permet à l'interface d'afficher l'utilisateur connecté et de savoir s'il peut se déconnecter.
func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"mode": s.mode, "user": userOf(r), "can_logout": s.mode != AuthBasic})
}

/* ---------- pages serveur minimales (erreurs, déconnexion) ---------- */

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="fr"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>IF-XT UI</title><link rel="stylesheet" href="/style.css"></head>
<body class="plain"><main class="login-card"><h1>{{.Title}}</h1><p class="sub">{{.Message}}</p>
{{if .Href}}<p><a class="button primary" href="{{.Href}}">{{.Label}}</a></p>{{end}}</main></body></html>`))

func infoPage(w http.ResponseWriter, status int, title, message, label, href string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	pageTmpl.Execute(w, map[string]string{"Title": title, "Message": message, "Label": label, "Href": href})
}

func (s *Server) loggedOut(w http.ResponseWriter, r *http.Request) {
	infoPage(w, http.StatusOK, "Vous êtes déconnecté",
		"Votre session sur cette interface est fermée. La session de votre fournisseur d'identité reste ouverte : se reconnecter peut être immédiat.",
		"Se reconnecter", loginPath)
}

/* ---------- adresse du client derrière un proxy ---------- */

// Par défaut, les proxys de confiance sont les réseaux locaux et privés (conteneur voisin, réseau Docker).
var defaultTrusted = mustCIDRs("127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7")

func mustCIDRs(list ...string) []*net.IPNet {
	nets, err := ParseProxies(strings.Join(list, ","))
	if err != nil {
		panic(err)
	}
	return nets
}

// ParseProxies lit une liste d'adresses ou de réseaux CIDR séparés par des virgules.
func ParseProxies(list string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			ip := net.ParseIP(item)
			if ip == nil {
				return nil, &net.ParseError{Type: "adresse IP", Text: item}
			}
			if ip.To4() != nil {
				item += "/32"
			} else {
				item += "/128"
			}
		}
		_, n, err := net.ParseCIDR(item)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Server) isTrusted(ip net.IP) bool {
	for _, n := range s.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP retourne l'adresse du client : celle de la connexion, sauf si elle vient d'un proxy de confiance,
// auquel cas on lit X-Forwarded-For de droite à gauche en sautant les proxys de confiance (un en-tête forgé par
// le client se retrouve à gauche de ce que le proxy ajoute).
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !s.isTrusted(peer) {
		return host
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil {
			return host
		}
		if !s.isTrusted(ip) {
			return ip.String()
		}
	}
	return host
}

// redirectURL est l'adresse de retour enregistrée auprès du fournisseur OIDC.
func (s *Server) redirectURL() string {
	u := url.URL{Scheme: s.publicURL.Scheme, Host: s.publicURL.Host, Path: "/auth/callback"}
	return u.String()
}
