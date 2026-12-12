package server

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeIdP simule un fournisseur OIDC (Pocket ID) : découverte, jeton, userinfo. Il vérifie PKCE et l'authentification du client.
type fakeIdP struct {
	srv        *httptest.Server
	clientID   string
	secret     string
	redirect   string
	challenge  string // capturé depuis l'URL d'autorisation redirigée par le serveur testé
	nonce      string
	claims     map[string]any // surcharge des revendications du jeton d'identité (nil : suppression)
	userinfo   map[string]any
	issuer     string // surcharge de l'émetteur annoncé par la découverte
	tokenCode  int
	userHits   int
	privateKey *rsa.PrivateKey
	keyID      string
	tokenAlg   string
	badSig     bool
}

func jwt(p *fakeIdP, claims map[string]any) string {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	alg := p.tokenAlg
	if alg == "" {
		alg = "RS256"
	}
	input := enc(map[string]string{"alg": alg, "kid": p.keyID, "typ": "JWT"}) + "." + enc(claims)
	digest := sha256.Sum256([]byte(input))
	signature, _ := rsa.SignPKCS1v15(rand.Reader, p.privateKey, crypto.SHA256, digest[:])
	if p.badSig {
		signature[0] ^= 0xff
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeIdP{clientID: "ifxt", secret: "s3cret", redirect: "https://mail.example.org/auth/callback", tokenCode: 200,
		privateKey: privateKey, keyID: "test-key"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		issuer := p.srv.URL
		if p.issuer != "" {
			issuer = p.issuer
		}
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": p.srv.URL + "/authorize", "token_endpoint": p.srv.URL + "/token",
			"jwks_uri": p.srv.URL + "/jwks", "userinfo_endpoint": p.srv.URL + "/userinfo",
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		e := p.privateKey.PublicKey.E
		var exponent []byte
		for e > 0 {
			exponent = append([]byte{byte(e)}, exponent...)
			e >>= 8
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": p.keyID, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(p.privateKey.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(exponent),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if p.tokenCode != 200 {
			w.WriteHeader(p.tokenCode)
			w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		ok := r.Method == "POST" && r.PostForm.Get("grant_type") == "authorization_code" && r.PostForm.Get("code") == "good-code" &&
			r.PostForm.Get("redirect_uri") == p.redirect && r.PostForm.Get("client_id") == p.clientID &&
			base64.RawURLEncoding.EncodeToString(sum[:]) == p.challenge
		if p.secret != "" {
			id, secret, has := r.BasicAuth()
			ok = ok && has && id == p.clientID && secret == p.secret
		}
		if !ok {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"invalid_request"}`))
			return
		}
		claims := map[string]any{
			"iss": p.srv.URL, "aud": p.clientID, "sub": "user-1", "nonce": p.nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
			"preferred_username": "alice", "name": "Alice Martin", "email": "alice@example.org", "email_verified": true,
		}
		for k, v := range p.claims {
			if v == nil {
				delete(claims, k)
			} else {
				claims[k] = v
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"id_token": jwt(p, claims), "access_token": "at-123", "token_type": "Bearer"})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		p.userHits++
		if r.Header.Get("Authorization") != "Bearer at-123" {
			w.WriteHeader(401)
			return
		}
		info := map[string]any{"sub": "user-1", "groups": []string{"family"}}
		for k, v := range p.userinfo {
			info[k] = v
		}
		json.NewEncoder(w).Encode(info)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func newOIDCServer(t *testing.T, idp *fakeIdP, mutate func(*OIDCConfig)) *Server {
	t.Helper()
	return newAuthServer(t, func(c *Config) {
		c.Auth = AuthOIDC
		c.Login, c.Password = "", ""
		c.OIDC = OIDCConfig{Issuer: idp.srv.URL, ClientID: idp.clientID, ClientSecret: idp.secret}
		if mutate != nil {
			mutate(&c.OIDC)
		}
	})
}

// startLogin joue la première étape et retourne le cookie de flux et les paramètres envoyés au fournisseur.
func startLogin(t *testing.T, s *Server, idp *fakeIdP) (*http.Cookie, url.Values) {
	t.Helper()
	rec := req(s, "GET", "/auth/login", nil)
	if rec.Code != 302 {
		t.Fatalf("démarrage de la connexion : %d %s", rec.Code, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), idp.srv.URL+"/authorize?") {
		t.Fatalf("redirection : %s", rec.Header().Get("Location"))
	}
	q := loc.Query()
	idp.challenge, idp.nonce = q.Get("code_challenge"), q.Get("nonce")
	return cookieOf(rec, "__Host-"+flowCookie), q
}

func callback(s *Server, flowC *http.Cookie, query string) *httptest.ResponseRecorder {
	return req(s, "GET", "/auth/callback?"+query, withCookie(flowC))
}

func TestOIDCLoginRedirect(t *testing.T) {
	idp := newFakeIdP(t)
	s := newOIDCServer(t, idp, nil)

	c, q := startLogin(t, s, idp)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != int(flowTTL.Seconds()) {
		t.Fatalf("cookie de flux : %+v", c)
	}
	want := map[string]string{"response_type": "code", "client_id": "ifxt", "redirect_uri": "https://mail.example.org/auth/callback",
		"scope": "openid profile email groups", "code_challenge_method": "S256"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, attendu %q", k, q.Get(k), v)
		}
	}
	if len(q.Get("state")) < 16 || len(q.Get("nonce")) < 16 || len(q.Get("code_challenge")) != 43 {
		t.Fatalf("paramètres de sécurité faibles : %v", q)
	}
	_, q2 := startLogin(t, s, idp)
	if q2.Get("state") == q.Get("state") || q2.Get("nonce") == q.Get("nonce") {
		t.Fatal("state et nonce doivent changer à chaque connexion")
	}

	// les pages (hors API) renvoient vers la connexion ; l'API répond 401
	if rec := req(s, "GET", "/", nil); rec.Code != 302 || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("page sans session : %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := req(s, "GET", "/api/session", nil); rec.Code != 401 || rec.Header().Get("X-Auth-Mode") != "oidc" {
		t.Fatalf("API sans session : %d %v", rec.Code, rec.Header())
	}
	if rec := req(s, "GET", "/style.css", nil); rec.Code != 200 {
		t.Fatalf("feuille de style des pages d'erreur : %d", rec.Code)
	}
	if rec := req(s, "GET", "/login.html", nil); rec.Code != 302 {
		t.Fatalf("login.html n'a pas lieu d'être public en mode oidc : %d", rec.Code)
	}
}

func TestOIDCHappyPathConfidentialAndPublic(t *testing.T) {
	for name, secret := range map[string]string{"client confidentiel": "s3cret", "client public (PKCE seul)": ""} {
		idp := newFakeIdP(t)
		idp.secret = secret
		s := newOIDCServer(t, idp, func(o *OIDCConfig) { o.ClientSecret = secret })
		flowC, q := startLogin(t, s, idp)

		rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state")))
		if rec.Code != 302 || rec.Header().Get("Location") != "/" {
			t.Fatalf("%s : %d %s", name, rec.Code, rec.Body.String())
		}
		sess := cookieOf(rec, "__Host-"+sessionCookie)
		if sess == nil || !sess.HttpOnly || !sess.Secure {
			t.Fatalf("%s : cookie de session %+v", name, sess)
		}
		if used := cookieOf(rec, "__Host-"+flowCookie); used == nil || used.MaxAge >= 0 {
			t.Fatalf("%s : le cookie de flux doit être supprimé", name)
		}
		info := req(s, "GET", "/api/session", withCookie(sess))
		if info.Code != 200 || !strings.Contains(info.Body.String(), "Alice Martin") || !strings.Contains(info.Body.String(), `"mode":"oidc"`) {
			t.Fatalf("%s : session %d %s", name, info.Code, info.Body.String())
		}
	}
}

func TestOIDCCallbackRejections(t *testing.T) {
	idp := newFakeIdP(t)
	s := newOIDCServer(t, idp, nil)
	flowC, q := startLogin(t, s, idp)
	good := "code=good-code&state=" + url.QueryEscape(q.Get("state"))

	check := func(name string, rec *httptest.ResponseRecorder, code int) {
		t.Helper()
		if rec.Code != code || cookieOf(rec, "__Host-"+sessionCookie) != nil {
			t.Errorf("%s : %d (session=%v)", name, rec.Code, cookieOf(rec, "__Host-"+sessionCookie))
		}
	}
	check("sans cookie de flux", callback(s, nil, good), 400)
	check("état différent", callback(s, flowC, "code=good-code&state=autre"), 400)
	check("sans code", callback(s, flowC, "state="+url.QueryEscape(q.Get("state"))), 400)
	check("refus du fournisseur", callback(s, flowC, "error=access_denied&state="+url.QueryEscape(q.Get("state"))), 403)
	check("mauvais code", callback(s, flowC, "code=bad&state="+url.QueryEscape(q.Get("state"))), 502)
	// cookie de flux signé pour un autre usage (ici : une session) ou expiré
	forged := &http.Cookie{Name: flowC.Name, Value: s.signer.encode(s.sessionPurpose(), flow{State: q.Get("state"), Exp: time.Now().Add(time.Hour).Unix()})}
	check("cookie de flux d'un autre type", callback(s, forged, good), 400)
	s.now = func() time.Time { return time.Now().Add(flowTTL + time.Minute) }
	check("flux expiré", callback(s, flowC, good), 400)
	s.now = time.Now

	// le contrôle PKCE est réellement fait par le fournisseur : un autre vérificateur échoue
	otherFlow := &http.Cookie{Name: flowC.Name, Value: s.signer.encode("flow", flow{State: q.Get("state"), Nonce: q.Get("nonce"), Verifier: "pas-le-bon", Exp: time.Now().Add(time.Hour).Unix()})}
	check("PKCE", callback(s, otherFlow, good), 502)
	if rec := callback(s, flowC, good); rec.Code != 302 {
		t.Fatalf("le parcours normal doit encore aboutir : %d", rec.Code)
	}
}

func TestOIDCIDTokenValidation(t *testing.T) {
	now := time.Now()
	cases := map[string]map[string]any{
		"nonce différent":                    {"nonce": "autre"},
		"nonce absent":                       {"nonce": nil},
		"jeton expiré":                       {"exp": now.Add(-10 * time.Minute).Unix()},
		"émetteur inattendu":                 {"iss": "https://evil.example"},
		"audience inattendue":                {"aud": "autre-client"},
		"audience multiple sans azp":         {"aud": []string{"ifxt", "autre"}},
		"audience multiple mauvais azp":      {"aud": []string{"ifxt", "autre"}, "azp": "autre"},
		"azp incorrect avec audience simple": {"azp": "autre"},
		"sans sujet":                         {"sub": nil},
		"émis dans le futur":                 {"iat": now.Add(time.Hour).Unix()},
		"sans expiration":                    {"exp": nil},
	}
	for name, claims := range cases {
		idp := newFakeIdP(t)
		idp.claims = claims
		s := newOIDCServer(t, idp, nil)
		flowC, q := startLogin(t, s, idp)
		rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state")))
		if rec.Code != 502 || cookieOf(rec, "__Host-"+sessionCookie) != nil {
			t.Errorf("%s : jeton accepté (%d)", name, rec.Code)
		}
	}
	// audience multiple correcte avec azp
	idp := newFakeIdP(t)
	idp.claims = map[string]any{"aud": []string{"ifxt", "autre"}, "azp": "ifxt"}
	s := newOIDCServer(t, idp, nil)
	flowC, q := startLogin(t, s, idp)
	if rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state"))); rec.Code != 302 {
		t.Fatalf("audience multiple avec azp : %d", rec.Code)
	}
}

func TestOIDCJWKSRejectsInvalidSignaturesAndAlgorithms(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*fakeIdP)
	}{
		{name: "signature invalide", mut: func(p *fakeIdP) { p.badSig = true }},
		{name: "algorithme non pris en charge", mut: func(p *fakeIdP) { p.tokenAlg = "none" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idp := newFakeIdP(t)
			tc.mut(idp)
			s := newOIDCServer(t, idp, nil)
			flowC, q := startLogin(t, s, idp)
			rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state")))
			if rec.Code != 502 || cookieOf(rec, "__Host-"+sessionCookie) != nil {
				t.Fatalf("jeton invalide accepté : %d", rec.Code)
			}
		})
	}
}

func TestOIDCJWKSRefreshesAfterKeyRotation(t *testing.T) {
	idp := newFakeIdP(t)
	s := newOIDCServer(t, idp, nil)
	login := func() *httptest.ResponseRecorder {
		flowC, q := startLogin(t, s, idp)
		return callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state")))
	}
	if rec := login(); rec.Code != 302 {
		t.Fatalf("première clé JWKS : %d", rec.Code)
	}
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp.privateKey, idp.keyID = privateKey, "rotated-key"
	if rec := login(); rec.Code != 302 {
		t.Fatalf("clé JWKS après rotation : %d %s", rec.Code, rec.Body.String())
	}
}

func TestOIDCAuthorization(t *testing.T) {
	type tc struct {
		name    string
		cfg     func(*OIDCConfig)
		claims  map[string]any
		info    map[string]any
		want    int
		userHit bool
	}
	for _, c := range []tc{
		{name: "aucune restriction", want: 302},
		{name: "utilisateur autorisé par e-mail", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"ALICE@example.org"} }, want: 302},
		{name: "utilisateur autorisé par identifiant", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"alice"} }, want: 302},
		{name: "utilisateur autorisé par sub", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"user-1"} }, want: 302},
		{name: "utilisateur non listé", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"bob"} }, want: 403},
		{name: "e-mail non vérifié ne suffit pas", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"alice@example.org"} },
			claims: map[string]any{"email_verified": false, "preferred_username": nil}, want: 403},
		{name: "e-mail sans vérification ne suffit pas", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"alice@example.org"} },
			claims: map[string]any{"email_verified": nil, "preferred_username": nil}, want: 403},
		{name: "e-mail avec vérification mal typée ne suffit pas", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"alice@example.org"} },
			claims: map[string]any{"email_verified": "true", "preferred_username": nil}, want: 403},
		{name: "groupe dans le jeton", cfg: func(o *OIDCConfig) { o.AllowedGroups = []string{"admins"} },
			claims: map[string]any{"groups": []string{"admins", "x"}}, want: 302},
		{name: "groupe absent du jeton, trouvé via userinfo", cfg: func(o *OIDCConfig) { o.AllowedGroups = []string{"family"} }, want: 302, userHit: true},
		{name: "mauvais groupe", cfg: func(o *OIDCConfig) { o.AllowedGroups = []string{"admins"} }, want: 403, userHit: true},
		{name: "userinfo d'un autre sujet ignoré", cfg: func(o *OIDCConfig) { o.AllowedGroups = []string{"family"} },
			info: map[string]any{"sub": "intrus"}, want: 403, userHit: true},
		{name: "utilisateur ou groupe suffit", cfg: func(o *OIDCConfig) { o.AllowedUsers = []string{"bob"}; o.AllowedGroups = []string{"family"} }, want: 302, userHit: true},
	} {
		idp := newFakeIdP(t)
		idp.claims, idp.userinfo = c.claims, c.info
		s := newOIDCServer(t, idp, c.cfg)
		flowC, q := startLogin(t, s, idp)
		rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state")))
		hasSession := cookieOf(rec, "__Host-"+sessionCookie) != nil
		if rec.Code != c.want || hasSession != (c.want == 302) {
			t.Errorf("%s : %d (session=%v)", c.name, rec.Code, hasSession)
		}
		if (idp.userHits > 0) != c.userHit {
			t.Errorf("%s : appels userinfo = %d", c.name, idp.userHits)
		}
	}
}

func TestOIDCProviderProblems(t *testing.T) {
	// découverte : émetteur annoncé différent de celui configuré
	idp := newFakeIdP(t)
	idp.issuer = "https://autre.example"
	s := newOIDCServer(t, idp, nil)
	if rec := req(s, "GET", "/auth/login", nil); rec.Code != 502 || !strings.Contains(rec.Body.String(), "indisponible") {
		t.Fatalf("émetteur incohérent : %d", rec.Code)
	}

	// fournisseur arrêté : page d'erreur, pas de panique
	idp = newFakeIdP(t)
	s = newOIDCServer(t, idp, nil)
	idp.srv.Close()
	if rec := req(s, "GET", "/auth/login", nil); rec.Code != 502 {
		t.Fatalf("fournisseur arrêté : %d", rec.Code)
	}

	// le point de terminaison « token » répond en erreur
	idp = newFakeIdP(t)
	idp.tokenCode = 500
	s = newOIDCServer(t, idp, nil)
	flowC, q := startLogin(t, s, idp)
	if rec := callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state"))); rec.Code != 502 {
		t.Fatalf("token en erreur : %d", rec.Code)
	}
}

func TestOIDCLogoutAndPages(t *testing.T) {
	idp := newFakeIdP(t)
	s := newOIDCServer(t, idp, nil)
	flowC, q := startLogin(t, s, idp)
	sess := cookieOf(callback(s, flowC, "code=good-code&state="+url.QueryEscape(q.Get("state"))), "__Host-"+sessionCookie)

	rec := send(t, s, "POST", "/auth/logout", map[string]any{}, withCookie(sess))
	if out := cookieOf(rec, sess.Name); rec.Code != 204 || out == nil || out.MaxAge >= 0 {
		t.Fatalf("déconnexion : %d %+v", rec.Code, out)
	}
	rec = req(s, "GET", "/auth/logged-out", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "déconnecté") || !strings.Contains(rec.Body.String(), `href="/auth/login"`) {
		t.Fatalf("page de déconnexion : %d %s", rec.Code, rec.Body.String())
	}
	// un message d'erreur du fournisseur n'est jamais interprété comme du HTML
	rec = callback(s, flowC, "error=%3Cscript%3Ealert(1)%3C%2Fscript%3E&state="+url.QueryEscape(q.Get("state")))
	if strings.Contains(rec.Body.String(), "<script>") {
		t.Fatalf("injection HTML dans la page d'erreur : %s", rec.Body.String())
	}
}

func TestOIDCMetadataIsCached(t *testing.T) {
	idp := newFakeIdP(t)
	s := newOIDCServer(t, idp, nil)
	hits := 0
	inner := idp.srv.Config.Handler
	idp.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "openid-configuration") {
			hits++
		}
		inner.ServeHTTP(w, r)
	})
	for i := 0; i < 3; i++ {
		startLogin(t, s, idp)
	}
	if hits != 1 {
		t.Fatalf("la découverte doit être mise en cache : %d appels", hits)
	}
}
