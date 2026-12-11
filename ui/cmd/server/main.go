// Commande server : interface web (consultation et éditeurs de configuration) du moteur mailfilter.
//
// Variables d'environnement (voir ui/README.md pour la liste complète) :
//
//	MAILFILTER_UI_URL       URL publique de l'interface (origine autorisée en CORS) — obligatoire
//	MAILFILTER_UI_AUTH      basic (défaut), password ou oidc
//	MAILFILTER_UI_LOGIN     identifiant (modes basic et password)
//	MAILFILTER_UI_PASSWORD  mot de passe (modes basic et password)
//	MAILFILTER_DB           base SQLite du moteur (défaut /data/mailfilter.sqlite3)
//	MAILFILTER_RULES        fichier rules.yaml modifiable (optionnel)
//	MAILFILTER_LLM          fichier llm.yaml modifiable (optionnel)
//	MAILFILTER_ACCOUNTS     fichier accounts.yaml modifiable (optionnel)
//	MAILFILTER_UI_ADDR      adresse d'écoute (défaut :8080)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"imapfilter-xt/ui/internal/server"
	"imapfilter-xt/ui/internal/store"
	"imapfilter-xt/ui/web"
)

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// healthcheck interroge /healthz en local : l'image finale n'a ni shell ni curl.
func healthcheck(addr string) int {
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + host + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}

func main() {
	check := flag.Bool("healthcheck", false, "vérifie qu'une instance locale répond, puis quitte")
	flag.Parse()

	addr := getenv("MAILFILTER_UI_ADDR", ":8080")
	if *check {
		os.Exit(healthcheck(addr))
	}

	cfg, err := server.ConfigFromEnv(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.PublicURL.Scheme == "http" && !strings.HasPrefix(cfg.PublicURL.Hostname(), "localhost") &&
		cfg.PublicURL.Hostname() != "127.0.0.1" {
		log.Printf("ATTENTION : %s n'est pas en HTTPS, les identifiants et les cookies circuleraient en clair (placez un reverse proxy TLS devant)", cfg.PublicURL)
	}
	log.Printf("authentification : %s", cfg.Auth)
	switch cfg.Auth {
	case server.AuthOIDC:
		if len(cfg.OIDC.AllowedUsers) == 0 && len(cfg.OIDC.AllowedGroups) == 0 {
			log.Printf("ATTENTION : aucune restriction MAILFILTER_UI_OIDC_ALLOWED_USERS / _GROUPS : tout compte accepté par le client OIDC %q peut modifier les règles ; restreignez-le côté fournisseur", cfg.OIDC.ClientID)
		}
		log.Printf("adresse de retour à déclarer chez le fournisseur : %s://%s/auth/callback", cfg.PublicURL.Scheme, cfg.PublicURL.Host)
	}
	if cfg.Auth != server.AuthBasic && cfg.SessionSecret == "" {
		log.Printf("sessions : clé aléatoire, les connexions seront fermées à chaque redémarrage (définissez MAILFILTER_UI_SESSION_SECRET pour les conserver)")
	}

	st := store.New(getenv("MAILFILTER_DB", "/data/mailfilter.sqlite3"))
	defer st.Close()

	srv := &http.Server{
		Addr:              addr,
		Handler:           server.New(cfg, st, web.FS()).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	log.Printf("interface disponible sur %s (URL publique : %s)", addr, cfg.PublicURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
