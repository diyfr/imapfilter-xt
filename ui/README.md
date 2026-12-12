# MailFilter UI

Interface web de [imapfilter-xt](../README.md) : **consultation** des décisions du moteur (lecture seule sur la base SQLite) et éditeurs de configuration pour `rules.yaml`, `llm.yaml` et `accounts.yaml`. Serveur Go autonome, pages en JavaScript vanilla embarquées dans le binaire, conteneur séparé du moteur.

- Go ≥ 1.27, `net/http` de la bibliothèque standard, pas de framework.
- Dépendances : [`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite) (SQLite en Go pur, donc sans CGO) et [`go.yaml.in/yaml/v3`](https://pkg.go.dev/go.yaml.in/yaml/v3) (lecture/écriture des YAML).
- Côté navigateur : modules ES natifs, aucune bibliothèque, aucun build.
- Image `scratch` d'environ 15 Mo.

## Démarrage rapide

Avec Docker Compose (service `ui` de [../docker/docker-compose.yml](../docker/docker-compose.yml)) :

```sh
cd docker
export MAILFILTER_UI_LOGIN=admin MAILFILTER_UI_PASSWORD='un-mot-de-passe-solide'
docker compose up -d --build ui
# puis http://localhost:8080
```

En développement, sans Docker :

```sh
cd ui
MAILFILTER_UI_URL=http://localhost:8080 \
MAILFILTER_UI_LOGIN=admin MAILFILTER_UI_PASSWORD=secret \
MAILFILTER_DB=../data/mailfilter.sqlite3 MAILFILTER_RULES=../config/rules.yaml \
MAILFILTER_LLM=../config/llm.yaml MAILFILTER_ACCOUNTS=../config/accounts.yaml \
go run ./cmd/server
```

Tests : `go test ./...` (le test de conformité lit [../tests/rules_conformance.json](../tests/rules_conformance.json)).

## Configuration

Uniquement par variables d'environnement.

| Variable | Défaut | Rôle |
|---|---|---|
| `MAILFILTER_UI_URL` | — (obligatoire) | URL publique de l'interface, ex. `https://mail.example.org`. Son origine est la **seule** autorisée en CORS ; toute autre origine reçoit 403. |
| `MAILFILTER_UI_AUTH` | `basic` | Mode d'authentification : `basic`, `password` ou `oidc` (voir [Authentification](#authentification)). |
| `MAILFILTER_UI_LOGIN`, `MAILFILTER_UI_PASSWORD` | — | Identifiant et mot de passe, obligatoires en modes `basic` et `password`. |
| `MAILFILTER_UI_SESSION_SECRET` | aléatoire | Clé de signature des sessions (≥ 16 caractères), modes `password` et `oidc`. Sans elle, les connexions sont fermées à chaque redémarrage. |
| `MAILFILTER_UI_SESSION_TTL` | `12h` | Durée d'une session (`5m` à `720h`). |
| `MAILFILTER_UI_TRUSTED_PROXIES` | réseaux privés et loopback | Proxys dont l'en-tête `X-Forwarded-For` est cru (CIDR ou IP, séparés par des virgules). |
| `MAILFILTER_UI_OIDC_*` | — | Mode `oidc` uniquement : voir ci-dessous. |
| `MAILFILTER_DB` | `/data/mailfilter.sqlite3` | Base du moteur, ouverte en lecture seule. |
| `MAILFILTER_RULES` | `/config/rules.yaml` (dans l'image) | Fichier de règles modifiable. Vide : éditeur de règles désactivé. |
| `MAILFILTER_LLM` | `/config/llm.yaml` (dans l'image) | Fichier de configuration LLM modifiable. Vide : éditeur LLM désactivé. Pour un chemin personnalisé, définissez la variable dans l'environnement du service `ui` aussi. La clé API reste dans une variable d'environnement ; seul son nom est enregistré dans ce fichier. |
| `MAILFILTER_ACCOUNTS` | `/config/accounts.yaml` (dans l'image) | Fichier de comptes modifiable. Vide : éditeur de comptes désactivé. Les valeurs de `secret_env` sont uniquement des noms de variables ; les secrets IMAP ne sont ni lus ni renvoyés par l'interface. |
| `MAILFILTER_UI_ADDR` | `:8080` | Adresse d'écoute. |
| `MAILFILTER_STATUS_FILE` | `<dossier de la base>/last_run` | Fichier d'état du dernier cycle écrit par le moteur (affiché dans la synthèse). |

Le serveur refuse de démarrer si une variable obligatoire pour le mode choisi manque. Il signale au démarrage une URL `http://` hors `localhost`.

## Authentification

L'interface est prévue pour être déployée **derrière un reverse proxy qui termine le HTTPS**. Trois modes, au choix :

| Mode | Principe | À choisir quand |
|---|---|---|
| `basic` (défaut) | HTTP Basic, fenêtre du navigateur, pas de déconnexion. | Usage personnel, mise en place la plus simple. |
| `password` | Page de connexion, session par cookie signé, bouton de déconnexion. | Un seul utilisateur, sans fournisseur d'identité. |
| `oidc` | OpenID Connect (code + PKCE) : l'authentification est déléguée, ex. à [Pocket ID](https://github.com/pocket-id/pocket-id). | Plusieurs utilisateurs, SSO, passkeys, double authentification. |

### Mode `password`

```sh
MAILFILTER_UI_AUTH=password
MAILFILTER_UI_URL=https://mail.example.org
MAILFILTER_UI_LOGIN=admin
MAILFILTER_UI_PASSWORD=…
MAILFILTER_UI_SESSION_SECRET=…   # ex. : openssl rand -hex 32
```

Les sessions sont sans état (cookie signé HMAC, `HttpOnly`, `SameSite=Lax`, `Secure` et préfixe `__Host-` dès que l'URL est en HTTPS). Changer le login, le mot de passe ou la clé ferme toutes les sessions.

### Mode `oidc`

| Variable | Défaut | Rôle |
|---|---|---|
| `MAILFILTER_UI_OIDC_ISSUER` | — (obligatoire) | URL de l'émetteur ; `/.well-known/openid-configuration` doit y répondre. HTTPS exigé (sauf loopback ou `ALLOW_HTTP`). |
| `MAILFILTER_UI_OIDC_CLIENT_ID` | — (obligatoire) | Identifiant du client. |
| `MAILFILTER_UI_OIDC_CLIENT_SECRET` | vide | Secret du client. Vide : client **public**, protégé par PKCE seul. |
| `MAILFILTER_UI_OIDC_SCOPES` | `openid profile email groups` | Portées demandées. |
| `MAILFILTER_UI_OIDC_ALLOWED_USERS` | — | Utilisateurs admis : e-mail vérifié, `preferred_username` ou `sub`. |
| `MAILFILTER_UI_OIDC_ALLOWED_GROUPS` | — | Groupes admis (claim `groups`). |
| `MAILFILTER_UI_OIDC_ALLOW_HTTP` | `false` | Autorise un émetteur en `http://` (réseau interne de confiance seulement). |

Si ni utilisateurs ni groupes ne sont listés, **tout compte accepté par le client OIDC est admis** (un avertissement est journalisé) : restreignez l'accès chez le fournisseur ou ici.

**Avec Pocket ID**

1. Déployez Pocket ID derrière votre proxy (`APP_URL`, `ENCRYPTION_KEY`, image `ghcr.io/pocket-id/pocket-id:v2`).
2. *OIDC Clients → Add* : nom libre, **URL de retour** `https://<MAILFILTER_UI_URL>/auth/callback`. Gardez PKCE activé ; un client confidentiel (secret généré) ou public convient.
3. Onglet d'accès : choisissez les groupes autorisés. Tant qu'aucun n'est choisi, personne n'a accès.
4. Reportez l'identifiant (et le secret) dans l'interface :

```sh
MAILFILTER_UI_AUTH=oidc
MAILFILTER_UI_URL=https://mail.example.org
MAILFILTER_UI_OIDC_ISSUER=https://id.example.org
MAILFILTER_UI_OIDC_CLIENT_ID=…
MAILFILTER_UI_OIDC_CLIENT_SECRET=…
MAILFILTER_UI_SESSION_SECRET=…
```

Le conteneur de l'interface doit pouvoir joindre l'émetteur (l'échange du code et la lecture du JWKS se font de serveur à serveur) ; avec Pocket ID sur le même réseau Docker, utilisez `INTERNAL_APP_URL` côté Pocket ID si l'adresse publique n'est pas résolvable depuis ce réseau. Le parcours a été vérifié contre Pocket ID 2.x (découverte, consentement, code, jeton, groupes, déconnexion).

Particularités :

- La déconnexion ferme la session **de l'interface** seulement ; la session du fournisseur reste ouverte (page « Vous êtes déconnecté » avec lien de reconnexion).
- Le jeton d'identité n'a pas sa signature vérifiée : il est reçu directement de l'émetteur en TLS (OpenID Connect Core §3.1.3.7). Émetteur, client, expiration et nonce sont contrôlés.
- Les droits ne sont évalués qu'à la connexion ; un retrait de groupe ne prend effet qu'à l'expiration de la session (`SESSION_TTL`).

### Derrière un proxy

Le proxy doit transmettre `Host` et `X-Forwarded-For`. L'adresse réelle du client sert à limiter les tentatives (10 échecs en 5 minutes) : l'en-tête n'est cru que s'il vient d'un proxy de `MAILFILTER_UI_TRUSTED_PROXIES` (par défaut, les réseaux privés et loopback). Limitez ce réglage à votre proxy si l'interface est joignable par d'autres machines.

## Pages

| Page | Contenu |
|---|---|
| **Décisions** | Liste paginée avec filtres (compte, boîte, décision, origine règle/LLM, statut d'action, règle, dossier cible, période, confiance minimale, recherche texte dans sujet, expéditeur, Message-ID, règle, raison), raccourcis (« À traiter », « Suggestions du LLM », « Déplacés »…), tri par colonne, export CSV du résultat filtré, fiche détaillée (journal du message, classification LLM, annulation, autres traitements du même Message-ID). |
| **Journal** | Entrées du journal de traitement filtrables par niveau, événement, compte, UID, texte et période. |
| **Synthèse** | Compteurs et liens vers les listes filtrées, activité par jour, répartitions (statuts, décisions, origines, règles, comptes), état et pauses des comptes, usage du LLM, date du dernier cycle. |
| **Règles** | Éditeur de règles, voir ci-dessous. |
| **Configuration LLM** | Formulaire d'édition de `llm.yaml` : endpoint, modèles, limites, options et catégories. |
| **Comptes** | Formulaire d'édition de `accounts.yaml` : comptes IMAP, options TLS et noms des variables d'environnement de secrets. |

Les filtres, le tri et la page courante sont dans l'URL (`#/decisions?status=failed&page=2`) : un état est partageable et rechargeable. L'expéditeur, le sujet, etc. ne sont affichés que si le moteur les enregistre (`MAILFILTER_STORE_HEADERS`, activé par défaut) ; la base d'un moteur plus ancien est lue sans erreur, les colonnes manquantes restent vides.

**Présentation** : thème clair unique, façon application (barre latérale avec l'état du moteur, fil d'Ariane, tableaux denses à en-tête fixe, pastilles colorées par statut / décision / origine, filtres dans une fenêtre déroulante avec leurs valeurs actives affichées en pastilles, détail d'une décision dans un panneau latéral). Aucune police, icône ni script externe : les icônes sont des SVG générés par `web/static/lib.js` et le style tient dans `web/static/style.css` (variables en tête de fichier pour changer les couleurs).

## Éditeur de règles

L'édition se fait par formulaires contextuels ; **le YAML est un résultat**, affiché en bas de page, jamais saisi.

- Chaque règle est une carte « Si… alors… » avec : *Modifier*, *Activer/Désactiver*, *↑/↓*, *Dupliquer*, *Supprimer*. Les cartes sont classées dans l'ordre d'évaluation du moteur (priorité décroissante, puis ordre du fichier).
- *↑/↓* déplace une règle d'un cran dans cet ordre en redistribuant les priorités existantes et en réordonnant le fichier : l'ordre obtenu est exact même en cas d'égalité.
- *Modifier* ouvre un formulaire : identifiant, commentaire, priorité, type (décisive / indicative), comptes concernés, conditions, action et dossier. Les conditions s'ajoutent par menu (expéditeur, domaine, destinataire, sujet, texte, en-tête, pièce jointe, Reply-To) ; les valeurs se saisissent en pastilles (plusieurs valeurs = l'une OU l'autre) ; les groupes ET / OU / NON / « sauf si » peuvent s'imbriquer.
- **Validation** : à chaque modification, le document est envoyé au serveur, qui renvoie les erreurs (avec le chemin exact, ex. `rules[2].match.all[1].from`) et des avertissements non bloquants (compte inconnu de la base, action ignorée d'une règle indicative). Tant qu'il reste une erreur, les boutons de validation et d'enregistrement restent inactifs.
- **Enregistrement** : le YAML est produit, relu, revalidé et relu à l'identique avant d'être écrit. L'écriture est atomique (fichier temporaire, `fsync`, renommage) et conserve les permissions du fichier. Rien n'est écrit si le contenu est identique.
- **Historique** : l'ancienne version est copiée dans `rules.yaml.history/rules-AAAAMMJJTHHMMSSZ-<empreinte>.yaml` (30 dernières). Le bouton *Historique* en recharge une dans l'éditeur sans rien écrire.
- **Modification concurrente** : chaque lecture renvoie une révision (empreinte du contenu) ; un enregistrement fondé sur une révision périmée est refusé (409). Un fichier modifié ailleurs n'est jamais écrasé en silence.
- **Fichier illisible ou invalide** : il est affiché avec ses erreurs ; il peut être remplacé en enregistrant (l'ancienne version est conservée).
- **Commentaires** : chaque règle a un champ `comment`. Les commentaires `#` d'un YAML édité à la main ne sont pas conservés ; l'éditeur le signale. Le moteur prend en compte le nouveau fichier à son prochain cycle.

## Éditeur de configuration LLM

L'onglet **Configuration LLM** édite le endpoint, les modèles essayés, les catégories et les options de traitement. La validation reprend les contraintes du moteur Lua et vérifie aussi les clés inconnues, les limites de taille et les valeurs numériques. La valeur de `api_key_env` est seulement le nom d'une variable : aucune clé secrète n'est lue ni enregistrée par l'interface.

L'enregistrement est atomique, conserve les permissions et refuse les révisions périmées (409). La version remplacée est sauvegardée dans `llm.yaml.history/` (30 dernières versions). Les commentaires YAML ne sont pas recopiés dans la nouvelle version, mais l'ancienne version complète est sauvegardée.

L'API n'effectue aucun appel au fournisseur LLM. Elle signale toutefois quand un endpoint non local peut recevoir le contenu des messages, et avertit si `apply: true` peut entraîner des déplacements automatiques. Toute personne autorisée à se connecter à l'interface peut modifier cette configuration, comme les règles.

## Éditeur de comptes

La page **Comptes** lit et édite `accounts.yaml` via l'API, valide les champs et affiche les avertissements TLS, de création de dossiers et de purge IMAP. `expunge` est activé par défaut ; le désactiver conserve dans la boîte source les messages marqués `\Deleted` après déplacement. L'interface ne vérifie jamais si les secrets nommés par `secret_env` existent et ne propose pas de test de connexion IMAP : ces secrets restent dans l'environnement du moteur.

L'écriture est atomique, conserve les permissions et refuse les révisions périmées (409). Les versions remplacées sont sauvegardées dans `accounts.yaml.history/` (30 dernières). Les commentaires YAML ne sont pas conservés dans le nouveau fichier, mais la version précédente complète est sauvegardée. La validation refuse les champs inconnus et retire les champs inconnus des réponses de lecture.

### Une validation, deux implémentations

La validité d'un fichier de règles est définie par [`src/rules.lua`](../src/rules.lua) (moteur) et portée en Go dans [`internal/rules`](internal/rules/validate.go). Le corpus [`tests/rules_conformance.json`](../tests/rules_conformance.json) est lu par les tests Lua (`tests/rules_conformance.lua`) et Go (`internal/rules/rules_test.go`) : les deux doivent s'accorder sur la validité **et** sur le chemin de la première erreur. **Toute évolution des règles de validité se fait des deux côtés, avec un nouveau cas dans le corpus.**

Le Go applique en plus des limites propres à l'interface (500 règles, 8 niveaux d'imbrication, 200 valeurs par liste, 500 caractères par valeur, fichier ≤ 1 Mo), plus strictes que le moteur.

Le sérialiseur Go est testé contre le vrai `lyaml` du moteur (YAML 1.1) : les chaînes ambiguës (`no`, `Yes`, `123`, `null`, `2026-01-01`…) sont écrites entre guillemets pour être relues à l'identique.

## API

Tout est sous authentification (voir ci-dessus), sauf `/healthz` et `/auth/*`. `GET /api/session` donne l'utilisateur connecté. Les réponses sont en JSON ; les erreurs ont la forme `{"error": "…"}`.

| Méthode et chemin | Rôle |
|---|---|
| `GET /healthz` | Sonde (sans authentification, indépendante de la base). |
| `GET /api/decisions` | Page de décisions. Paramètres : `account`, `mailbox`, `decision`, `source`, `rule`, `status`, `folder` (valeurs multiples séparées par des virgules ou répétées), `q`, `since`, `until` (`AAAA-MM-JJ` ou RFC 3339), `min_conf`, `max_conf`, `with_reason=1`, `page`, `size` (≤ 200), `sort`, `dir=asc|desc`. Retourne `items`, `total`, `page`, `pages`. |
| `GET /api/decisions/{id}` | Décision avec journal du message, classification LLM, annulation, historique du Message-ID. |
| `GET /api/decisions.csv` | Export CSV (mêmes filtres, 50 000 lignes max, UTF-8 avec BOM, formules de tableur neutralisées). |
| `GET /api/logs` | Journal : `account`, `level`, `event`, `mailbox`, `uid`, `q`, `since`, `until`, pagination. |
| `GET /api/facets` | Valeurs existantes de chaque filtre. |
| `GET /api/summary?days=30` | Agrégats (1 à 365 jours). |
| `GET /api/rules` | Document de règles, révision, problèmes, YAML brut, état (`available`, `writable`, `exists`). |
| `POST /api/rules/validate` | `{"doc": …}` → `{ok, issues, warnings, yaml}`. N'écrit rien. |
| `PUT /api/rules` | `{"doc": …, "revision": "…"}` : valide et écrit. 422 si invalide, 409 si révision périmée. |
| `GET /api/rules/history` | Versions sauvegardées. |
| `GET /api/rules/history/{name}` | Contenu d'une version. |
| `GET /api/llm` | Configuration LLM, révision, problèmes, avertissements, YAML et état (`available`, `writable`, `exists`). |
| `POST /api/llm/validate` | `{"doc": …}` → `{ok, issues, warnings, yaml}`. N'écrit rien. |
| `PUT /api/llm` | `{"doc": …, "revision": "…"}` : valide et écrit atomiquement. 422 si invalide, 409 si révision périmée ; l'ancienne version est sauvegardée. |
| `GET /api/accounts` | Comptes, révision, problèmes, avertissements, YAML et état (`available`, `writable`, `exists`). Les valeurs de secrets ne sont jamais renvoyées. |
| `POST /api/accounts/validate` | `{"doc": …}` → `{ok, issues, warnings, yaml}`. N'écrit rien et ne vérifie pas les variables d'environnement. |
| `PUT /api/accounts` | `{"doc": …, "revision": "…"}` : valide et écrit atomiquement. 422 si invalide, 409 si révision périmée ; l'ancienne version est sauvegardée. |

Le document de règles a exactement la forme du YAML (`{"version": 1, "rules": [...]}`).
Le document de comptes suit la forme de [../config/accounts.example.yaml](../config/accounts.example.yaml) (`{"version": 1, "accounts": [...]}`).

## Sécurité

- **Authentification** : trois modes (voir plus haut). Identifiant et mot de passe comparés en temps constant (empreintes SHA-256) ; une adresse est bloquée 5 minutes après 10 échecs, et chaque échec est ralenti. Cookies de session signés, `HttpOnly`, `SameSite=Lax` ; connexion et déconnexion exigent aussi l'en-tête des écritures. OIDC : `state`, `nonce` et PKCE S256, signature des ID Tokens vérifiée avec le JWKS du fournisseur (`RS256/384/512`, `PS256/384/512`, `ES256/384/512`), puis validation de l'émetteur, du client et des dates.
- **CORS** : seule l'origine de `MAILFILTER_UI_URL` (ou celle de l'hôte de la requête) est acceptée ; les autres reçoivent 403, y compris en pré-requête `OPTIONS`.
- **Écritures** (`PUT`, `POST`) : en plus de l'authentification et du contrôle d'origine, l'en-tête `X-Requested-With: mailfilter-ui` et `Content-Type: application/json` sont exigés ; corps limité à 2 Mo, champs inconnus refusés.
- **Base en lecture seule** : connexion SQLite `mode=ro`. Aucun SQL construit à partir de valeurs utilisateur : requêtes paramétrées, colonnes de tri et de filtre en liste blanche, jokers `LIKE` échappés.
- **Navigateur** : CSP stricte (`default-src 'none'`, scripts et styles `'self'`), `nosniff`, pas de référent, pas de cadre. Tout contenu de message est inséré comme texte (`textContent`), jamais en HTML.
- **Fichiers** : noms de versions de l'historique validés par expression régulière (pas de traversée de dossier) ; écriture atomique ; permissions conservées.
- **Conteneur** : utilisateur non-root (uid 1000, le même que le moteur), système de fichiers en lecture seule, aucune capacité, `no-new-privileges`, écoute sur `127.0.0.1` par défaut.

Limites à connaître :

- **Pas de TLS** dans l'application : le reverse proxy HTTPS est obligatoire hors de la machine (sans lui, mot de passe et cookies circulent en clair). Évitez d'exposer l'interface sur Internet sans fournisseur d'identité.
- **Pas de rôles** : toute personne authentifiée (ou admise par OIDC) peut consulter et modifier les règles, les comptes ainsi que la configuration LLM, notamment le fournisseur et `apply`.
- **Sessions sans état** : pas de révocation individuelle ; changer `MAILFILTER_UI_SESSION_SECRET` les ferme toutes.
- **Accès en écriture à `config/`** : le renommage atomique impose de monter le dossier, pas le seul fichier ; le conteneur peut donc modifier aussi `accounts.yaml` (identifiants de compte, sans mot de passe) et `llm.yaml`.
- **uid** : la base SQLite est en mode WAL ; le conteneur doit pouvoir créer le fichier `-shm` à côté d'elle, d'où l'uid identique à celui du moteur. Les dossiers `data/` et `config/` doivent être accessibles en écriture pour cet uid.

## Organisation du code

```
ui/
├── cmd/server/main.go            point d'entrée, arrêt propre, option -healthcheck
├── internal/
│   ├── server/                   routes, authentification, CORS, en-têtes, API des données et des éditeurs
│   ├── store/                    accès SQLite en lecture seule (filtres, pagination, synthèse, facettes)
│   ├── rules/                    validation, lecture et écriture YAML du fichier de règles
│   ├── llmconfig/                validation, lecture et écriture YAML de llm.yaml
│   └── accountsconfig/           validation, lecture et écriture YAML de accounts.yaml
├── web/
│   ├── embed.go                  go:embed des pages
│   └── static/
│       ├── index.html, style.css
│       ├── app.js                routage par fragment, vues Décisions, Journal, Synthèse
│       ├── rules.js              éditeur de règles
│       ├── llm.js                éditeur de configuration LLM
│       ├── accounts.js           éditeur de comptes
│       └── lib.js                utilitaires partagés (DOM, appels API)
├── Dockerfile                    build Go puis image scratch
└── go.mod
```

Deux choix à garder en tête pour la maintenance :

- Le schéma SQLite est la propriété du moteur (`src/store.lua`). Le serveur lit le schéma réel (colonnes et tables présentes) et s'y adapte ; il ne crée ni ne modifie jamais rien. Un changement de schéma côté moteur se répercute dans `internal/store` et dans les tests, dont la base de test recopie ce schéma.
- Les pages sont servies depuis le binaire : toute modification de `web/static/` demande de reconstruire l'image.



### Rappels commandes usuelles de dev Golang


Mettre à jour la version Goland  
```bash
go mod edit -go 1.27.0 
```
> Changement de version -> Impacts : Version de l'image Docker de base dans Dockerfile + Image de build dans le Jenkinsfile  
> Possible impact sur le debugger -> `go install github.com/go-delve/delve/cmd/dlv@latest`

Mettre à jour les dépendances    
```bash
go get -u ./...
```

Vérifier les CVEs  
```bash
govulncheck ./...
```
> Si MAJ de la version de Golang majeure (ex: 1.25 -> 1.26) il faudra mettre à jour ce scanner de vulnérabilités  `go install golang.org/x/vuln/cmd/govulncheck@latest`

Lancer les test
```bash
go clean -testcache
go test -v -coverprofile="coverage.out" ./...  
go tool cover -func coverage.out
```
Détail couverture TU par fichier
```bash
go tool cover -html coverage.out
```
