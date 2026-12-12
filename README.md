# MailFilter familial

Tri automatique de boîtes mail IMAP, auto-hébergé. Le moteur (Lua / IMAPFilter + SQLite + YAML) lit les nouveaux messages, applique vos règles prioritaires, peut confier à un LLM les messages sans règle, puis les déplace (ou simule le déplacement) en journalisant chaque décision. Une interface web séparée permet de consulter les décisions et d'éditer les règles.

## RAPPEL
**Avertissement et exclusion de responsabilité.** Ce logiciel est fourni « tel quel », sans garantie d'aucune sorte, expresse ou implicite (voir la [licence MIT](LICENSE)). Il déplace des e-mails, peut transmettre suivant configuration, leur contenu à un service de LLM tiers et expose une interface d'administration : une règle erronée, une erreur de configuration, un défaut du logiciel ou une réponse inexacte du LLM peut entraîner un message mal classé, perdu de vue ou exposé.   
**L'auteur décline toute responsabilité** pour tout dommage direct ou indirect (perte ou fuite de courriels ou de données, indisponibilité, coûts d'API, etc.) lié à son installation, sa configuration ou son utilisation.   
**L'utilisateur en est seul responsable** : il lui revient de vérifier les implémentations, de tester d'abord en dry-run (le mode par défaut), de sauvegarder ses boîtes, de sécuriser son déploiement (HTTPS, authentification, accès réseau), de vérifier les conditions de son fournisseur de messagerie et de LLM, et de respecter la réglementation applicable, notamment sur les données personnelles (RGPD).

## Vue d'ensemble

```
                 ┌────────────────────────── conteneur « imapfilter » (Lua) ──────────────────────────┐
 serveurs IMAP ◄─┤ cycle toutes les N secondes : liste des UID → règles → (LLM) → déplacement / simulation │
                 └──────┬─────────────────────────────┬──────────────────────────────┬────────────────┘
                        │ écrit                       │ lit                          │ appelle (facultatif)
                 data/mailfilter.sqlite3      config/rules.yaml,               API LLM compatible OpenAI
                        ▲ lit (lecture seule)  accounts.yaml, llm.yaml
                        │                             ▲ lit / écrit rules.yaml
                 ┌──────┴─────────────────────────────┴──────┐
                 │ conteneur « ui » (Go) : consultation et éditeur de règles │ → http://localhost:8080
                 └───────────────────────────────────────────┘
```

| Dossier | Contenu |
|---|---|
| [bin/](bin), [src/](src) | Moteur Lua : point d'entrée, règles, adaptateur IMAP, LLM, base SQLite |
| [config/](config) | Exemples de configuration (comptes, règles, LLM) à copier sans le suffixe `.example` |
| [docker/](docker) | `docker-compose.yml` (moteur + interface) |
| [ui/](ui) | Interface web en Go : [documentation](ui/README.md) |
| [tests/](tests) | Tests du moteur et corpus de conformité partagé avec l'interface |

## Sécurité / fonctionnement

- **Dry-run par défaut** : sans `MAILFILTER_APPLY=true`, aucune modification n'est faite sur le serveur ; les actions sont seulement journalisées (statut `simulated`).
- En mode APPLY, seules les actions `move`/`review` (déplacement vers un dossier existant) sont possibles. IMAPFilter peut marquer le message source `\Deleted` puis exécuter un `EXPUNGE` ; par défaut, cela supprime aussi les autres messages déjà marqués `\Deleted` dans cette boîte. Pour désactiver la purge automatique par compte, définir `expunge: false` dans `accounts.yaml` : les messages déplacés restent alors marqués `\Deleted` dans la boîte source jusqu'à une purge ultérieure.
- **Statut d'action persistant** : chaque décision est enregistrée *après* l'action avec son statut (`applied`, `simulated`, `failed`, `skipped`, `not_required`). Un message n'est ignoré par le cache que si son action est terminée pour le mode courant ; une action échouée, ou simulée puis passée en APPLY, est rejouée au cycle suivant sans relire le message. Un changement du contenu des règles invalide le cache.
- **Traitement incrémental** : le cycle liste d'abord les UID, charge le cache en une seule requête SQL, ignore les messages déjà traités et ne télécharge que les en-têtes des nouveaux (les plus récents d'abord). La structure MIME n'est lue que si une règle utilise `body_contains` / `has_attachment`, et seule la partie texte utile est téléchargée (jamais les pièces jointes).
- La clé de cache est `(account_id, mailbox, UIDVALIDITY, UID)`. **UIDVALIDITY est détecté automatiquement** à chaque exécution par une commande `STATUS` via `openssl s_client` (`bin/imap_status.sh`, certificat vérifié sauf `tls_verify: false`). La valeur `uidvalidity` de `accounts.yaml` n'est qu'un repli facultatif ; en cas de différence, la valeur du serveur l'emporte.
- Secrets lus dans la variable d'environnement référencée par `secret_env` ; aucun mot de passe dans le dépôt.
- Une erreur sur un message n'interrompt pas le traitement du compte (journalisée, comptée dans `erreurs`).

## Limites

Les décisions sont purgées au bout de 90 jours. Un message resté dans la boîte sans règle serait alors reclassé, donc renvoyé au LLM.  
imap_status.sh n'encode pas en UTF-7 un nom de boîte contenant des accents. Seule INBOX est couverte, sinon il faut renseigner uidvalidity dans accounts.yaml.  
Le limiteur de connexions garde en mémoire les adresses qui ont échoué, sans nettoyage global. Ce n'est pas gênant pour un usage normal.  
Pas de rôles lecture/écriture et pas de révocation individuelle des sessions. C'est documenté dans ui/README.md.  

## Exploitation

| Variable | Défaut | Rôle |
|---|---|---|
| `MAILFILTER_APPLY` | `false` | `true` pour déplacer réellement les messages |
| `MAILFILTER_INTERVAL` | `600` | secondes entre deux cycles |
| `MAILFILTER_MAX_MOVES` | `200` | déplacements max par compte et par cycle (`0` = illimité) ; le reste est reporté (`pending`) |
| `MAILFILTER_MAX_FETCH` | `500` | nouveaux messages lus max par compte et par cycle (`0` = illimité) |
| `MAILFILTER_BACKOFF_MAX` | `3600` | pause maximale d'un compte en échec (intervalle doublé à chaque échec consécutif) |
| `MAILFILTER_CREATE_FOLDERS` | `false` | crée les dossiers cibles manquants (aussi par compte : `create_folders`) |
| `MAILFILTER_RETENTION_DAYS` / `MAILFILTER_LOG_RETENTION_DAYS` | `90` / `30` | purge des décisions et des journaux SQLite |
| `MAILFILTER_STORE_HEADERS` | `true` | enregistre expéditeur, destinataire, sujet (tronqués à 200 caractères) et date de chaque message traité, pour l'interface web ; `false` pour ne stocker que les identifiants |

- **Un seul processus par volume** : `entrypoint.sh` prend un verrou (`data/mailfilter.lock`) ; une seconde instance sur le même volume s'arrête avec une erreur.
- **Purge IMAP par compte** : `expunge` dans `accounts.yaml` vaut `true` par défaut, pour conserver le comportement historique. À `false`, le moteur n'exécute pas la purge automatique après les déplacements (y compris les annulations) ; les messages sources restent marqués `\Deleted`.
- **Backoff par compte** : un compte en échec (authentification, réseau) est mis en pause (`account_state` en base) sans retarder les autres, ce qui évite aussi le blocage du compte par le fournisseur. Si imapfilter lui-même échoue, la boucle espace aussi ses exécutions.
- **Healthcheck** : chaque cycle écrit `data/last_run` ; `bin/healthcheck.sh` (HEALTHCHECK Docker) signale un cycle trop ancien ou aucun compte réussi.
- **Annulation** : les déplacements appliqués sont journalisés. Pour les annuler (le message est retrouvé par Message-ID dans le dossier cible, puis ne sera plus jamais redéplacé) :

```sh
MAILFILTER_UNDO_ACCOUNT=padawan MAILFILTER_UNDO_SINCE=2026-12-09 \
MAILFILTER_UNDO_RULE=known_newsletter \
imapfilter -c bin/undo.lua            # simulation ; ajouter MAILFILTER_APPLY=true pour restaurer
```

## Classification par LLM (facultative)

Quand **aucune règle ne s'applique** à un message, il peut être soumis à un LLM compatible OpenAI (API `chat/completions` : OpenAI, Azure, Ollama, LM Studio, etc.). Inspiré de [imapfilter-llm-sort](https://github.com/jiqiren/imapfilter-llm-sort).

1. Copier `config/llm.example.yaml` vers `config/llm.yaml` (ou `MAILFILTER_LLM`), définir les catégories et exporter la clé (`OPENAI_API_KEY` par défaut).
2. Sans ce fichier, ou avec `enabled: false`, aucun contenu de message n'est envoyé.

- **Les règles restent prioritaires** : seul un message sans règle décisive est envoyé au LLM. Un message traité n'est plus renvoyé : le résultat est conservé par Message-ID et par configuration de prompt (`llm_cache`), même si les règles changent.
- **Le LLM ne choisit que parmi vos catégories** (chacune associée à un dossier et à une action `move` ou `review`). Une catégorie inconnue, une réponse invalide ou une confiance inférieure à `min_confidence` laissent le message sans classement (« en cas de doute, rien »).
- **Propositions d'abord** : avec `apply: false` (défaut), les décisions du LLM sont enregistrées (statut `suggested`, raison et confiance en base et dans les journaux) mais aucun message n'est déplacé. Passer `apply: true` pour les exécuter ; elles sont alors soumises à `MAILFILTER_APPLY`, au plafond `MAILFILTER_MAX_MOVES` et à l'annulation (`bin/undo.lua`).
- **Chaîne de modèles** (`models: [petit, grand]`) : le modèle suivant est essayé en cas de délai, d'erreur HTTP, de limite de débit (relances exponentielles) ou de réponse invalide.
- **Garde-fous** : `max_calls_per_run`, circuit ouvert après 3 échecs consécutifs (les messages non classés sont retentés au cycle suivant, sans décision enregistrée), corps tronqué (`truncation`), texte du message uniquement (jamais les pièces jointes), consignes anti-injection dans le message système et courriel transmis séparément comme données JSON non fiables. Cette séparation réduit l'ambiguïté, sans garantir qu'un modèle résiste à toute injection.
- **Confidentialité** : l'expéditeur, le destinataire, le sujet et le début du corps des messages sans règle sont envoyés à `url`. Pour les garder chez vous, utilisez un modèle local ; un compte peut être exclu avec `llm: false` dans `accounts.yaml`.
- Modifier les catégories ou le prompt reclasse les messages restés sans règle. Le suivi des appels et des jetons figure dans la sortie de chaque cycle.

## Interface web : consultation et éditeurs de configuration

Le dossier [ui/](ui) contient un serveur Go autonome (conteneur séparé du moteur, image `scratch` d'environ 15 Mo, pages JavaScript vanilla embarquées) qui offre :

- **Consultation** (lecture seule sur la base) : décisions avec filtres, tri, pagination et export CSV ; journal ; synthèse (compteurs, activité, état des comptes, usage du LLM).
- **Éditeurs de règles, LLM et comptes** : formulaires, validation par le serveur, enregistrement atomique avec sauvegarde des versions et détection des modifications concurrentes. Le YAML n'est qu'un résultat, jamais saisi.

Il se configure par variables d'environnement : `MAILFILTER_UI_URL` (URL publique, origine autorisée en CORS) est obligatoire ; `MAILFILTER_DB`, `MAILFILTER_RULES`, `MAILFILTER_LLM`, `MAILFILTER_ACCOUNTS` et `MAILFILTER_UI_ADDR` ont des valeurs par défaut dans l'image. L'authentification se choisit avec `MAILFILTER_UI_AUTH` : `basic` (défaut, identifiant et mot de passe), `password` (page de connexion et session par cookie) ou `oidc` (OpenID Connect, par exemple [Pocket ID](https://github.com/pocket-id/pocket-id)). Le service `ui` de [docker/docker-compose.yml](docker/docker-compose.yml) partage `data/` (base) et `config/` (règles, comptes et configuration LLM, en écriture) avec le moteur et n'écoute que sur `127.0.0.1:8080` ; il n'y a pas de TLS dans l'application, l'interface est prévue derrière un reverse proxy HTTPS.

```sh
cd docker
export MAILFILTER_UI_LOGIN=admin MAILFILTER_UI_PASSWORD='un-mot-de-passe-solide'
docker compose up -d --build        # moteur + interface, puis http://localhost:8080
```

Points à retenir :

- La validation des règles existe en Lua (moteur) et en Go (éditeur) ; les deux sont comparées par le corpus [tests/rules_conformance.json](tests/rules_conformance.json). Toute évolution de ce qui est valide se fait des deux côtés.
- Les éditeurs écrivent dans `config/` : le conteneur `ui` peut donc modifier aussi `accounts.yaml`, et les utilisateurs authentifiés peuvent changer le fournisseur LLM ou activer l'application automatique. Ne l'exposez qu'à des personnes autorisées à modifier ces réglages.
- Les commentaires `#` d'un `rules.yaml` édité à la main ne sont pas conservés par l'éditeur (l'ancienne version reste dans `config/rules.yaml.history/`) ; utilisez le champ `comment` de chaque règle.
- Le moteur enregistre expéditeur, destinataire, sujet et date de chaque message pour l'afficher (`MAILFILTER_STORE_HEADERS=false` pour s'en abstenir) ; la base existante est migrée automatiquement.

Documentation complète (pages, authentification et mise en place de Pocket ID, API, sécurité, organisation du code) : [ui/README.md](ui/README.md).

## Qualité du filtrage

- En-têtes décodés (RFC 2047 : `=?UTF-8?B?...?=`, `=?ISO-8859-1?Q?...?=`) avant évaluation.
- Texte des messages : `text/plain` de préférence (sinon `text/html` converti en texte), décodage base64 / quoted-printable, charsets UTF-8 / ISO-8859-1 / ISO-8859-15 / cp1252.
- Comparaisons `*_contains` insensibles à la casse **et aux accents** (`ete` trouve `Été`). Les comparaisons d'adresses (`from`, `from_domain`, `reply_to_differs_from`) se font sur l'adresse seule, sans le nom affiché (un faux domaine placé dans le nom d'affichage n'est donc pas pris en compte).
- Pièces jointes : parties nommées ou `application/*` (hors signatures).
- Dossiers cibles : séparateur `.` ou `/` indifférent, noms accentués encodés en UTF-7 IMAP, création optionnelle.
- L'empreinte des règles porte sur leur contenu fonctionnel : modifier un commentaire ou la mise en forme du YAML n'invalide plus le cache.


## Prérequis

- IMAPFilter 2.8.x (Lua intégré)
- LuaRocks compatibles avec la version Lua embarquée
- `openssl` (détection d'UIDVALIDITY), `curl` (appels LLM) et `ca-certificates`
- `lyaml`, `lsqlite3`

Exemple (adapter `--lua-version` à la version embarquée par votre IMAPFilter) :

[install lua](https://www.lua.org/download.html)  windows -> `winget install -e --id DEVCOM.Lua`   
[install Luarocks](https://luarocks.github.io/luarocks/releases/) 
[depuis les sources](https://github.com/luarocks/luarocks/blob/main/docs/installation_instructions_for_unix.md)     

Prérequis sur ubuntu
```bash
sudo apt install build-essential libreadline-dev unzip
sudo apt update
sudo apt install -y libyaml-dev 
sudo apt-get install sqlite3
sudo apt-get install libsqlite3-dev 
```
```sh
luarocks install lyaml
luarocks install lsqlite3
```

## Configuration

1. Copier `config/accounts.example.yaml` vers `config/accounts.yaml`.
2. Remplacer serveur, utilisateur et nom de variable d'environnement (`uidvalidity` est facultatif, voir ci-dessous).
3. Exporter le secret avant le lancement : `export MAILFILTER_IMAP_PADAWAN='mot-de-passe-ou-app-password'`.
4. Copier/adapter `config/rules.example.yaml` vers `config/rules.yaml`.
5. Définir les chemins si besoin : `MAILFILTER_ACCOUNTS` (défaut `config/accounts.yaml`), `MAILFILTER_RULES` (défaut `config/rules.yaml`), `MAILFILTER_DB`. Dans l'image Docker, ces variables pointent vers `/home/imapfilter/config` et `/home/imapfilter/data`.
6. Passer en mode réel avec `MAILFILTER_APPLY=true` (après vérification du dry-run dans les logs).

`accounts.yaml`, `rules.yaml`, les fichiers `*.env` et `data/` ne doivent pas être commités : ils sont ignorés par Git.

### Vérifier manuellement le UIDVALIDITY (facultatif)

**En ligne de commande**

```bash
openssl s_client -crlf -connect votre-fournisseur.com:PORT
a1 LOGIN votre.email@domaine.com votre_mot_de_passe
a2 STATUS INBOX (UIDVALIDITY)
```

Réponse attendue
```bash
* STATUS INBOX (UIDVALIDITY 1584920134)
a2 OK STATUS completed
```

Fermer la session
```bash
a3 LOGOUT
```

**Avec un script python**

```python
import imaplib

serveur = "://votre-fournisseur.com"
email = "votre.email@domaine.com"
mot_de_passe = "votre_mot_de_passe"

mail = imaplib.IMAP4_SSL(serveur)
mail.login(email, mot_de_passe)

# Récupération du statut de INBOX
statut, reponse = mail.status("INBOX", "(UIDVALIDITY)")
print(reponse[0].decode())

mail.logout()
```

## Lancer

Depuis la racine du projet, en utilisant le Lua embarqué dans IMAPFilter :

```sh
MAILFILTER_ACCOUNTS=config/accounts.yaml \
MAILFILTER_RULES=config/rules.yaml \
MAILFILTER_DB=data/mailfilter.sqlite3 \
imapfilter -c bin/mailfilter.lua
```

Le lancement parcourt toutes les boîtes configurées, évalue les règles sur les nouveaux messages et écrit décisions et statuts d'action dans SQLite. Sans `MAILFILTER_APPLY=true`, il ne modifie pas les messages sur le serveur.

## Règles supportées

- `from`, `from_domain`, `to`, `subject_contains`, `body_contains`
- `headers` (sous-ensemble exact / présence), `has_attachment`
- `reply_to_differs_from`
- combinaison `all` (ET), `any` (OU), `not`
- `except` (conditions d'exclusion)
- `accounts` (liste non vide d'IDs ; omission = tous)
- `enabled`, `priority`, `mode: decisive|advisory`, `comment` (texte libre, sans effet sur les décisions)
- actions `move`, `review` (déplacement, simulé tant que `MAILFILTER_APPLY` n'est pas `true`), `none`

Les tableaux d'une même propriété sont des alternatives (OU). Les propriétés distinctes dans un même bloc `match` sont combinées en ET. Les règles sont triées par priorité décroissante, puis ordre du fichier. La première règle `decisive` gagne. Une règle `advisory` est journalisée comme indication mais laisse l'évaluation continuer. `review` est une décision ferme.

**Validation stricte** : le fichier est refusé (le cycle s'arrête avant toute action) si une règle contient une clé inconnue, un `match` vide (il attraperait tous les messages), une valeur de critère vide ou une liste vide (`subject_contains: ""` correspondrait à tout), un `id` en dehors de `[A-Za-z0-9_-]`, un `id` dupliqué, ou une action `move`/`review` sans dossier. Cette validation est la même dans le moteur et dans l'éditeur web.

## Tests

```sh
lua tests/run.lua
```

Les tests du moteur de règles, de la conformité de la validation (`tests/rules_conformance.json`, partagé avec l'interface web) et du pipeline (adaptateur IMAP factice, SQLite en mémoire) sont autonomes ; ces derniers nécessitent `lsqlite3`. Les tests de l'interface web se lancent avec `cd ui && go test ./...`. Les scripts `tests/account.lua` et `tests/adapter.lua` sont des vérifications manuelles qui nécessitent un compte de test. Aucun test réseau n'est exécuté automatiquement.

## Structure

- `bin/mailfilter.lua` : point d'entrée IMAPFilter
- `bin/undo.lua` : annulation des déplacements
- `bin/imap_status.sh` : lecture d'UIDVALIDITY via `openssl s_client`
- `bin/healthcheck.sh` : sonde HEALTHCHECK Docker
- `src/rules.lua` : validation, tri, évaluation YAML, empreinte, besoins en données (texte, structure)
- `src/mime.lua` : décodage RFC 2047, transfert/charset, HTML, analyse de structure
- `src/llm.lua` : client LLM (prompt, chaîne de modèles, relances, cache, garde-fous) ; `src/json.lua` : JSON sans dépendance
- `src/util.lua` : comparaisons sans accents, base64, UTF-7 IMAP, empreinte
- `src/store.lua` : schéma SQLite, cache, statuts d'action, backoff par compte, purge, journal d'annulation
- `src/imapfilter_adapter.lua` : liste des UID, lecture à la demande, détection d'UIDVALIDITY
- `src/actions.lua` : exécution (ou simulation) des déplacements
- `src/pipeline.lua` : orchestration décision → action → statut
- `tests/` : tests unitaires (`rules_conformance.json` : corpus de validation partagé avec l'interface web)
- `config/` : exemples `accounts.example.yaml`, `rules.example.yaml`, `llm.example.yaml`
- `docker/docker-compose.yml` : moteur et interface ; `Dockerfile` et `entrypoint.sh` : image du moteur (boucle, verrou, backoff)
- `ui/` : interface web Go (consultation, éditeur de règles), voir [ui/README.md](ui/README.md)



### Build imapfilter sous ubuntu 24.04

```
apt install build-essential libssl-dev libpcre2-dev liblua5.4-dev
git clone https://github.com/lefcha/imapfilter
cd imapfilter/
make clean && make MYLIBS="-lm" LDFLAGS="-Wl,--export-dynamic"
make install
```

## Licence et responsabilité

Projet publié sous [licence MIT](LICENSE) : usage, modification et redistribution libres, **sans aucune garantie** et sans responsabilité des auteurs (voir l'avertissement en tête de ce document). Les composants tiers (IMAPFilter, lyaml, lsqlite3, SQLite, modernc.org/sqlite, etc.) restent soumis à leurs propres licences.
