package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxFailures   = 10
	failureWindow = 5 * time.Minute
)

// failureDelay ralentit les tentatives d'authentification échouées (modifiable par les tests).
var failureDelay = 400 * time.Millisecond

// limiter bloque temporairement une adresse après trop d'échecs d'authentification.
type limiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	now      func() time.Time
}

func newLimiter() *limiter {
	return &limiter{failures: map[string][]time.Time{}, now: time.Now}
}

func (l *limiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(ip)) >= maxFailures
}

func (l *limiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures[ip] = append(l.recent(ip), l.now())
}

func (l *limiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

// recent purge les échecs hors fenêtre (verrou déjà pris).
func (l *limiter) recent(ip string) []time.Time {
	cutoff := l.now().Add(-failureWindow)
	kept := l.failures[ip][:0]
	for _, t := range l.failures[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, ip)
		return nil
	}
	l.failures[ip] = kept
	return kept
}

// credentials compare identifiant et mot de passe en temps constant.
type credentials struct {
	login, password [sha256.Size]byte
}

func newCredentials(login, password string) credentials {
	return credentials{login: sha256.Sum256([]byte(login)), password: sha256.Sum256([]byte(password))}
}

func (c credentials) check(login, password string) bool {
	l := sha256.Sum256([]byte(login))
	p := sha256.Sum256([]byte(password))
	okLogin := subtle.ConstantTimeCompare(l[:], c.login[:])
	okPassword := subtle.ConstantTimeCompare(p[:], c.password[:])
	return okLogin&okPassword == 1
}

func (s *Server) basicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		if s.limiter.blocked(ip) {
			w.Header().Set("Retry-After", "300")
			writeError(w, http.StatusTooManyRequests, "trop d'échecs d'authentification, réessayez plus tard")
			return
		}
		login, password, ok := r.BasicAuth()
		if !ok || !s.creds.check(login, password) {
			if ok {
				s.limiter.fail(ip)
				time.Sleep(failureDelay)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="mailfilter", charset="UTF-8"`)
			writeError(w, http.StatusUnauthorized, "authentification requise")
			return
		}
		s.limiter.reset(ip)
		next.ServeHTTP(w, withUser(r, login))
	})
}

// cors n'autorise que l'origine publique configurée. Une requête d'une autre origine est refusée ;
// les requêtes de même origine (l'interface servie par ce serveur) passent sans en-têtes CORS.
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			switch {
			case origin == s.origin:
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Allow-Credentials", "true")
				h.Add("Vary", "Origin")
			case sameHost(origin, r.Host):
			default:
				writeError(w, http.StatusForbidden, "origine non autorisée")
				return
			}
		}
		if r.Method == http.MethodOptions {
			h := w.Header()
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Requested-With")
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, host)
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	csp := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self' " +
		s.origin + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
