# MailFilter familial — socle Phases 1 & 2

Prototype Lua/IMAPFilter + SQLite + YAML : connexion IMAP, lecture, cache, règles prioritaires, simulation et journalisation. Aucun LLM, aucune action IMAP d'écriture.

## Sécurité / limites de cette version

- Mode strictement observation/simulation : aucun `move_messages`, `delete_messages`, `copy_messages`, `store_flags` ou `add_flags` n'est appelé.
- Le connecteur utilise `select_all`, `fetch_header`, `fetch_body` et `fetch_structure` d'IMAPFilter. Il ne filtre jamais sur `is_seen`/`is_unseen` et ne demande jamais les flags.
- La clé de cache est `(account_id, mailbox, UIDVALIDITY, UID)`. IMAPFilter expose `check_status()` mais cette API standard ne fournit pas UIDVALIDITY. Pour éviter une fausse garantie, l'adaptateur exige `uidvalidity` explicitement dans `accounts.yaml` et refuse de traiter si absent. Il faut relever la valeur réelle par un client IMAP/commande STATUS externe, puis la mettre à jour si le serveur la change. L'automatisation STATUS/UIDVALIDITY sera finalisée après validation de la méthode d'accès au protocole pour la version d'IMAPFilter installée.
- Récupération des secrets par variable d'environnement référencée (`secret_env`) ; aucun mot de passe dans le dépôt.
- YAML parsé via LuaRocks `lyaml`, SQLite via `lsqlite3`.

## Prérequis

- IMAPFilter 2.8.x (Lua intégré)
- LuaRocks compatibles avec la version Lua embarquée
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
sudo apt-get sqlite3
sudo apt-get install libsqlite3-dev 
```
```sh
luarocks install lyaml
luarocks install lsqlite3
```

## Configuration

1. Copier `config/accounts.example.yaml` vers `config/accounts.yaml`.
2. Remplacer serveur, utilisateur, UIDVALIDITY et nom de variable d'environnement.
3. Exporter le secret avant le lancement : `export MAILFILTER_IMAP_PADAWAN='mot-de-passe-ou-app-password'`.
4. Copier/adapter `config/family.example.yaml` vers `config/family.yaml`.
5. Définir les chemins : `MAILFILTER_ACCOUNTS`, `MAILFILTER_RULES`, `MAILFILTER_DB`.

`accounts.yaml` et les secrets ne doivent pas être commités. Le fichier `config/accounts.yaml` est ignoré par Git.

### Récupérer le UIDVALIDITY du dossier Inbox d'un compte IMAP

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
MAILFILTER_RULES=config/rules.example.yaml \
MAILFILTER_DB=data/mailfilter.sqlite3 \
imapfilter -c bin/mailfilter.lua
```

Le lancement parcourt toutes les boîtes configurées, lit les messages, évalue les règles et écrit les décisions dans SQLite. Il ne modifie pas les messages sur le serveur.

## Règles supportées

- `from`, `from_domain`, `to`, `subject_contains`, `body_contains`
- `headers` (sous-ensemble exact / présence), `has_attachment`
- `reply_to_differs_from`
- combinaison `all` (ET), `any` (OU), `not`
- `except` (conditions d'exclusion)
- `accounts` (liste d'IDs ; omission = tous)
- `enabled`, `priority`, `mode: decisive|advisory`
- actions simulées `move`, `review`, `none`

Les tableaux d'une même propriété sont des alternatives (OU). Les propriétés distinctes dans un même bloc `match` sont combinées en ET. Les règles sont triées par priorité décroissante, puis ordre du fichier. La version du YAML est fingerprintée de manière déterministe pour invalider le cache quand son contenu change. La première règle `decisive` gagne. Une règle `advisory` est journalisée comme indication mais laisse l'évaluation continuer. `review` est une décision ferme.

## Tests

```sh
lua tests/run.lua
```

Les tests du moteur de règles sont autonomes. Les tests SQLite nécessitent `lsqlite3`. Les tests IMAP réels nécessitent un compte de test et doivent être faits après configuration. Aucun test réseau n'est exécuté automatiquement.

## Structure

- `bin/mailfilter.lua` : point d'entrée IMAPFilter
- `src/rules.lua` : validation, tri et évaluation YAML
- `src/store.lua` : schéma SQLite, cache et logs
- `src/imapfilter_adapter.lua` : lecture IMAPFilter en lecture seule
- `src/pipeline.lua` : orchestration
- `tests/` : tests unitaires



### Build imapfilter sous ubuntu 24.04

```
apt install build-essential libssl-dev libpcre2-dev liblua5.4-dev
git clone https://github.com/lefcha/imapfilter
cd imapfilter/
make clean && make MYLIBS="-lm" LDFLAGS="-Wl,--export-dynamic"
make install
```