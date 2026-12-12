package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OIDCConfig décrit le fournisseur d'identité (Pocket ID, Keycloak, Authelia…).
type OIDCConfig struct {
	Issuer        string   // URL de l'émetteur, ex. https://id.example.org (son /.well-known/openid-configuration est lu)
	ClientID      string   //
	ClientSecret  string   // vide : client public (PKCE seul)
	Scopes        []string // défaut : openid profile email groups
	AllowedUsers  []string // e-mail, nom d'utilisateur ou « sub » autorisés (vide : pas de restriction ici)
	AllowedGroups []string // groupes autorisés (vide : pas de restriction ici)
	AllowHTTP     bool     // autorise un émetteur en http:// hors boucle locale (réseau interne de confiance)
}

const (
	flowTTL      = 10 * time.Minute
	oidcSkew     = time.Minute
	oidcBodyMax  = 1 << 20
	metadataTTL  = time.Hour
	metadataWait = 10 * time.Second
)

type oidcMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint"`
	AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
}

type oidcJWKSet struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcJWK struct {
	Kty    string   `json:"kty"`
	Kid    string   `json:"kid"`
	Use    string   `json:"use"`
	Alg    string   `json:"alg"`
	KeyOps []string `json:"key_ops"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	Crv    string   `json:"crv"`
	X      string   `json:"x"`
	Y      string   `json:"y"`
}

type oidcClient struct {
	cfg  OIDCConfig
	http *http.Client
	now  func() time.Time

	mu      sync.Mutex
	meta    *oidcMeta
	fetched time.Time
	lastErr error
	lastTry time.Time

	jwksMu             sync.Mutex
	jwksURI            string
	jwks               []oidcJWK
	jwksFetched        time.Time
	jwksUnknownLastTry time.Time
}

func newOIDC(cfg OIDCConfig, now func() time.Time) *oidcClient {
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email", "groups"}
	}
	return &oidcClient{
		cfg: cfg, now: now,
		http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// ValidateOIDC contrôle la configuration au démarrage.
func ValidateOIDC(cfg OIDCConfig) error {
	if cfg.Issuer == "" || cfg.ClientID == "" {
		return errors.New("MAILFILTER_UI_OIDC_ISSUER et MAILFILTER_UI_OIDC_CLIENT_ID sont obligatoires en mode oidc")
	}
	return checkEndpoint("MAILFILTER_UI_OIDC_ISSUER", cfg.Issuer, cfg.AllowHTTP)
}

func checkEndpoint(name, raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s : URL invalide", name)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if allowHTTP || host == "localhost" || net.ParseIP(host).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("%s doit être en https (ou http sur localhost, ou MAILFILTER_UI_OIDC_ALLOW_HTTP=true) : %s", name, raw)
}

func (c *oidcClient) metadata(ctx context.Context) (*oidcMeta, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.meta != nil && now.Sub(c.fetched) < metadataTTL {
		return c.meta, nil
	}
	if c.lastErr != nil && now.Sub(c.lastTry) < metadataWait {
		return nil, c.lastErr
	}
	c.lastTry = now
	meta, err := c.fetchMeta(ctx)
	if err != nil {
		c.lastErr = err
		if c.meta != nil {
			return c.meta, nil // on garde la dernière description connue si le fournisseur est indisponible
		}
		return nil, err
	}
	c.meta, c.fetched, c.lastErr = meta, now, nil
	return meta, nil
}

func (c *oidcClient) fetchMeta(ctx context.Context) (*oidcMeta, error) {
	issuer := strings.TrimRight(c.cfg.Issuer, "/")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fournisseur d'identité injoignable : %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("découverte OIDC : statut %d", resp.StatusCode)
	}
	var meta oidcMeta
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcBodyMax)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("découverte OIDC illisible : %w", err)
	}
	if strings.TrimRight(meta.Issuer, "/") != issuer {
		return nil, fmt.Errorf("l'émetteur annoncé (%q) ne correspond pas à MAILFILTER_UI_OIDC_ISSUER (%q)", meta.Issuer, c.cfg.Issuer)
	}
	for name, endpoint := range map[string]string{
		"authorization_endpoint": meta.AuthorizationEndpoint,
		"token_endpoint":         meta.TokenEndpoint,
		"jwks_uri":               meta.JWKSURI,
	} {
		if endpoint == "" {
			return nil, fmt.Errorf("découverte OIDC : %s absent", name)
		}
		if err := checkEndpoint(name, endpoint, c.cfg.AllowHTTP); err != nil {
			return nil, err
		}
	}
	if meta.UserinfoEndpoint != "" {
		if err := checkEndpoint("userinfo_endpoint", meta.UserinfoEndpoint, c.cfg.AllowHTTP); err != nil {
			return nil, err
		}
	}
	return &meta, nil
}

/* ---------- jeton d'identité et revendications ---------- */

type oidcClaims struct {
	Iss               string          `json:"iss"`
	Sub               string          `json:"sub"`
	Aud               json.RawMessage `json:"aud"`
	Azp               string          `json:"azp"`
	Exp               float64         `json:"exp"`
	Iat               float64         `json:"iat"`
	Nonce             string          `json:"nonce"`
	Email             string          `json:"email"`
	EmailVerified     any             `json:"email_verified"`
	PreferredUsername string          `json:"preferred_username"`
	Name              string          `json:"name"`
	Groups            json.RawMessage `json:"groups"`
}

func stringsOf(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}

func (c oidcClaims) emailTrusted() bool {
	v, ok := c.EmailVerified.(bool)
	return ok && v
}

func (c oidcClaims) display() string {
	for _, v := range []string{c.Name, c.PreferredUsername, c.Email, c.Sub} {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *oidcClient) verifyIDToken(ctx context.Context, meta *oidcMeta, raw, nonce string) (oidcClaims, error) {
	var cl oidcClaims
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return cl, errors.New("jeton d'identité mal formé")
	}
	var header struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
		B64  *bool    `json:"b64"`
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(headerJSON, &header) != nil ||
		header.Alg == "" || len(header.Crit) != 0 || (header.B64 != nil && !*header.B64) {
		return cl, errors.New("en-tête du jeton d'identité invalide")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &cl) != nil {
		return cl, errors.New("jeton d'identité illisible")
	}
	key, err := c.signingKey(ctx, meta.JWKSURI, header.Kid, header.Alg)
	if err != nil {
		return cl, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !verifyJWKSignature(key, header.Alg, []byte(parts[0]+"."+parts[1]), signature) {
		return cl, errors.New("signature du jeton d'identité invalide")
	}
	now := float64(c.now().Unix())
	skew := oidcSkew.Seconds()
	switch {
	case cl.Iss != meta.Issuer:
		return cl, errors.New("émetteur du jeton inattendu")
	case cl.Sub == "":
		return cl, errors.New("jeton sans sujet")
	case cl.Exp == 0 || now > cl.Exp+skew:
		return cl, errors.New("jeton d'identité expiré")
	case cl.Iat != 0 && cl.Iat > now+skew:
		return cl, errors.New("jeton d'identité émis dans le futur")
	case cl.Nonce == "" || subtle.ConstantTimeCompare([]byte(cl.Nonce), []byte(nonce)) != 1:
		return cl, errors.New("nonce invalide")
	}
	aud := stringsOf(cl.Aud)
	found := false
	for _, a := range aud {
		found = found || a == c.cfg.ClientID
	}
	if !found || (len(aud) > 1 && cl.Azp == "") || (cl.Azp != "" && cl.Azp != c.cfg.ClientID) {
		return cl, errors.New("audience du jeton inattendue")
	}
	return cl, nil
}

func (c *oidcClient) signingKey(ctx context.Context, uri, kid, alg string) (any, error) {
	c.jwksMu.Lock()
	defer c.jwksMu.Unlock()

	now := c.now()
	if c.jwksURI != uri {
		c.jwksURI, c.jwks, c.jwksFetched, c.jwksUnknownLastTry = uri, nil, time.Time{}, time.Time{}
	}
	refreshed := false
	if now.Sub(c.jwksFetched) >= metadataTTL {
		if err := c.fetchJWKSLocked(ctx, uri, now); err != nil {
			return nil, err
		}
		refreshed = true
	}
	if key, ok := selectJWK(c.jwks, kid, alg); ok {
		return key, nil
	}
	if refreshed {
		return nil, errors.New("aucune clé JWKS ne correspond au jeton")
	}

	// A recently refreshed set is not fetched again for each unknown kid.
	if !c.jwksUnknownLastTry.IsZero() && now.Sub(c.jwksUnknownLastTry) < metadataWait {
		return nil, errors.New("aucune clé JWKS ne correspond au jeton")
	}
	c.jwksUnknownLastTry = now
	if err := c.fetchJWKSLocked(ctx, uri, now); err != nil {
		return nil, err
	}
	if key, ok := selectJWK(c.jwks, kid, alg); ok {
		return key, nil
	}
	return nil, errors.New("aucune clé JWKS ne correspond au jeton")
}

func (c *oidcClient) fetchJWKSLocked(ctx context.Context, uri string, now time.Time) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return fmt.Errorf("URL JWKS invalide : %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("JWKS du fournisseur injoignable : %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS : statut %d", resp.StatusCode)
	}
	var set oidcJWKSet
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcBodyMax)).Decode(&set); err != nil {
		return fmt.Errorf("JWKS illisible : %w", err)
	}
	if len(set.Keys) == 0 {
		return errors.New("JWKS vide")
	}
	c.jwks, c.jwksFetched = set.Keys, now
	return nil
}

func selectJWK(keys []oidcJWK, kid, alg string) (any, bool) {
	var selected any
	matches := 0
	for _, jwk := range keys {
		if (kid != "" && jwk.Kid != kid) || (jwk.Use != "" && jwk.Use != "sig") ||
			(jwk.Alg != "" && jwk.Alg != alg) || !canVerify(jwk.KeyOps) {
			continue
		}
		key, ok := publicKey(jwk, alg)
		if !ok {
			continue
		}
		selected = key
		matches++
	}
	return selected, matches == 1
}

func canVerify(ops []string) bool {
	if len(ops) == 0 {
		return true
	}
	for _, op := range ops {
		if op == "verify" {
			return true
		}
	}
	return false
}

func publicKey(jwk oidcJWK, alg string) (any, bool) {
	switch {
	case strings.HasPrefix(alg, "RS") || strings.HasPrefix(alg, "PS"):
		if jwk.Kty != "RSA" {
			return nil, false
		}
		n, errN := base64.RawURLEncoding.DecodeString(jwk.N)
		e, errE := base64.RawURLEncoding.DecodeString(jwk.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			return nil, false
		}
		exponent := 0
		for _, b := range e {
			exponent = exponent<<8 | int(b)
		}
		modulus := new(big.Int).SetBytes(n)
		if modulus.BitLen() < 2048 || exponent < 3 || exponent%2 == 0 {
			return nil, false
		}
		return &rsa.PublicKey{N: modulus, E: exponent}, true
	case strings.HasPrefix(alg, "ES"):
		if jwk.Kty != "EC" {
			return nil, false
		}
		var curve elliptic.Curve
		switch jwk.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, false
		}
		if (alg == "ES256" && jwk.Crv != "P-256") ||
			(alg == "ES384" && jwk.Crv != "P-384") ||
			(alg == "ES512" && jwk.Crv != "P-521") {
			return nil, false
		}
		x, errX := base64.RawURLEncoding.DecodeString(jwk.X)
		y, errY := base64.RawURLEncoding.DecodeString(jwk.Y)
		if errX != nil || errY != nil {
			return nil, false
		}
		pub := &ecdsa.PublicKey{Curve: curve, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !curve.IsOnCurve(pub.X, pub.Y) {
			return nil, false
		}
		return pub, true
	default:
		return nil, false
	}
}

func verifyJWKSignature(key any, alg string, message, signature []byte) bool {
	var hash crypto.Hash
	switch alg {
	case "RS256", "PS256", "ES256":
		hash = crypto.SHA256
	case "RS384", "PS384", "ES384":
		hash = crypto.SHA384
	case "RS512", "PS512", "ES512":
		hash = crypto.SHA512
	default:
		return false
	}
	hasher := hash.New()
	_, _ = hasher.Write(message)
	digest := hasher.Sum(nil)
	switch {
	case strings.HasPrefix(alg, "RS"):
		pub, ok := key.(*rsa.PublicKey)
		return ok && rsa.VerifyPKCS1v15(pub, hash, digest, signature) == nil
	case strings.HasPrefix(alg, "PS"):
		pub, ok := key.(*rsa.PublicKey)
		return ok && rsa.VerifyPSS(pub, hash, digest, signature, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: hash}) == nil
	case strings.HasPrefix(alg, "ES"):
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok || len(signature) != 2*((pub.Curve.Params().BitSize+7)/8) {
			return false
		}
		size := len(signature) / 2
		r := new(big.Int).SetBytes(signature[:size])
		s := new(big.Int).SetBytes(signature[size:])
		return ecdsa.Verify(pub, digest, r, s)
	default:
		return false
	}
}

type tokenResponse struct {
	IDToken     string `json:"id_token"`
	AccessToken string `json:"access_token"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

func (c *oidcClient) exchange(ctx context.Context, meta *oidcMeta, code, verifier, redirect string) (*tokenResponse, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {c.cfg.ClientID}, "code_verifier": {verifier},
	}
	basic := false
	if c.cfg.ClientSecret != "" {
		basic = len(meta.AuthMethods) == 0
		for _, m := range meta.AuthMethods {
			basic = basic || m == "client_secret_basic"
		}
		if !basic {
			form.Set("client_secret", c.cfg.ClientSecret)
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, meta.TokenEndpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(c.cfg.ClientID), url.QueryEscape(c.cfg.ClientSecret))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("échange du code impossible : %w", err)
	}
	defer resp.Body.Close()
	var tok tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, oidcBodyMax)).Decode(&tok); err != nil && resp.StatusCode == http.StatusOK {
		return nil, errors.New("réponse du fournisseur illisible")
	}
	if resp.StatusCode != http.StatusOK || tok.Error != "" {
		return nil, fmt.Errorf("le fournisseur a refusé l'échange (%d %s %s)", resp.StatusCode, tok.Error, tok.ErrorDesc)
	}
	if tok.IDToken == "" {
		return nil, errors.New("le fournisseur n'a pas renvoyé de jeton d'identité (scope openid ?)")
	}
	return &tok, nil
}

func (c *oidcClient) userinfo(ctx context.Context, meta *oidcMeta, accessToken string) (oidcClaims, error) {
	var cl oidcClaims
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, meta.UserinfoEndpoint, nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return cl, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cl, fmt.Errorf("userinfo : statut %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, oidcBodyMax)).Decode(&cl)
	return cl, err
}

// complete ajoute les revendications absentes du jeton d'identité depuis userinfo, quand les listes
// d'autorisation en ont besoin.
func (c *oidcClient) complete(ctx context.Context, meta *oidcMeta, cl oidcClaims, accessToken string) oidcClaims {
	needUser := len(c.cfg.AllowedUsers) > 0 && cl.Email == "" && cl.PreferredUsername == ""
	needGroups := len(c.cfg.AllowedGroups) > 0 && cl.Groups == nil
	if (!needUser && !needGroups) || meta.UserinfoEndpoint == "" || accessToken == "" {
		return cl
	}
	info, err := c.userinfo(ctx, meta, accessToken)
	if err != nil || info.Sub != cl.Sub {
		return cl // userinfo d'un autre sujet : on ne mélange pas
	}
	if cl.Email == "" {
		cl.Email, cl.EmailVerified = info.Email, info.EmailVerified
	}
	if cl.PreferredUsername == "" {
		cl.PreferredUsername = info.PreferredUsername
	}
	if cl.Name == "" {
		cl.Name = info.Name
	}
	if cl.Groups == nil {
		cl.Groups = info.Groups
	}
	return cl
}

func (c *oidcClient) allowed(cl oidcClaims) bool {
	if len(c.cfg.AllowedUsers) == 0 && len(c.cfg.AllowedGroups) == 0 {
		return true
	}
	for _, u := range c.cfg.AllowedUsers {
		if u == cl.Sub || (cl.PreferredUsername != "" && strings.EqualFold(u, cl.PreferredUsername)) ||
			(cl.Email != "" && cl.emailTrusted() && strings.EqualFold(u, cl.Email)) {
			return true
		}
	}
	for _, g := range stringsOf(cl.Groups) {
		for _, want := range c.cfg.AllowedGroups {
			if g == want {
				return true
			}
		}
	}
	return false
}

/* ---------- parcours de connexion ---------- */

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Server) oidcLogin(w http.ResponseWriter, r *http.Request) {
	meta, err := s.oidc.metadata(r.Context())
	if err != nil {
		log.Printf("oidc : %v", err)
		infoPage(w, http.StatusBadGateway, "Fournisseur d'identité indisponible",
			"Impossible de joindre le fournisseur d'identité. Réessayez dans un instant.", "Réessayer", loginPath)
		return
	}
	f := flow{State: randomToken(16), Nonce: randomToken(16), Verifier: randomToken(32), Exp: s.now().Add(flowTTL).Unix()}
	s.setCookie(w, flowCookie, s.signer.encode("flow", f), flowTTL)

	target, _ := url.Parse(meta.AuthorizationEndpoint)
	q := target.Query()
	q.Set("response_type", "code")
	q.Set("client_id", s.oidc.cfg.ClientID)
	q.Set("redirect_uri", s.redirectURL())
	q.Set("scope", strings.Join(s.oidc.cfg.Scopes, " "))
	q.Set("state", f.State)
	q.Set("nonce", f.Nonce)
	q.Set("code_challenge", pkceChallenge(f.Verifier))
	q.Set("code_challenge_method", "S256")
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	var f flow
	cookie, err := r.Cookie(s.cookieName(flowCookie))
	s.clearCookie(w, flowCookie)
	if err != nil || !s.signer.decode("flow", cookie.Value, &f) || f.Exp <= s.now().Unix() {
		infoPage(w, http.StatusBadRequest, "Connexion expirée", "La demande de connexion a expiré ou n'a pas été initiée depuis ce navigateur.", "Recommencer", loginPath)
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		log.Printf("oidc : refus du fournisseur : %s %s", e, q.Get("error_description"))
		infoPage(w, http.StatusForbidden, "Connexion refusée", "Le fournisseur d'identité a refusé la connexion ("+e+").", "Recommencer", loginPath)
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 || q.Get("code") == "" {
		infoPage(w, http.StatusBadRequest, "Connexion invalide", "La réponse du fournisseur d'identité ne correspond pas à la demande.", "Recommencer", loginPath)
		return
	}

	meta, err := s.oidc.metadata(r.Context())
	if err == nil {
		var tok *tokenResponse
		if tok, err = s.oidc.exchange(r.Context(), meta, q.Get("code"), f.Verifier, s.redirectURL()); err == nil {
			var cl oidcClaims
			if cl, err = s.oidc.verifyIDToken(r.Context(), meta, tok.IDToken, f.Nonce); err == nil {
				cl = s.oidc.complete(r.Context(), meta, cl, tok.AccessToken)
				if !s.oidc.allowed(cl) {
					log.Printf("oidc : accès refusé à %q (%s)", cl.display(), cl.Sub)
					infoPage(w, http.StatusForbidden, "Accès refusé", "Votre compte n'est pas autorisé à utiliser cette interface.", "Changer de compte", loginPath)
					return
				}
				s.issueSession(w, cl.display(), cl.Sub)
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
	}
	log.Printf("oidc : connexion échouée : %v", err)
	infoPage(w, http.StatusBadGateway, "Connexion impossible", "La connexion n'a pas abouti. Réessayez ; si le problème persiste, consultez les journaux du serveur.", "Réessayer", loginPath)
}
