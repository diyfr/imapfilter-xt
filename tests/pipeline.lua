-- Tests du pipeline avec un adaptateur IMAP factice et un vrai SQLite en mémoire.
package.path = './src/?.lua;' .. package.path
options = options or {}
options.expunge = true
local ok_sqlite = pcall(require, 'lsqlite3')
if not ok_sqlite then
    print('SKIP - tests du pipeline (lsqlite3 absent)')
    return
end

local Rules = require('rules')
local Store = require('store')
local Pipeline = require('pipeline')
local Actions = require('actions')
local RealAdapter = require('imapfilter_adapter')

local function eq(a, b, msg)
    assert(a == b, (msg or 'égalité') .. ': attendu ' .. tostring(b) .. ', reçu ' .. tostring(a))
end

local SUBJECTS = {
    [2] = 'Bonjour'
}

local function new_env(folders, uids)
    local env = {
        moves = {},
        expunges = {},
        created = {},
        fetches = {},
        last_req = nil,
        fail_move = false,
        uids = uids or {1, 2},
        folders = folders
    }
    local account = {
        list_all = function()
            return env.folders
        end,
        create_mailbox = function(_, name)
            env.created[#env.created + 1] = name
            env.folders[#env.folders + 1] = name
            return true
        end,
        subscribe_mailbox = function()
            return true
        end
    }
    setmetatable(account, {
        __index = function(_, name)
            return {
                name = name,
                move_messages = function(box, dest, set)
                    env.expunges[#env.expunges + 1] = options.expunge
                    if env.fail_move then
                        error('move failed')
                    end
                    for _, item in ipairs(set) do
                        assert(item[1] == box, 'la boîte source doit être celle de la paire')
                        env.moves[#env.moves + 1] = name .. ':' .. tostring(item[2]) .. '->' .. tostring(dest.name)
                    end
                    return true
                end
            }
        end
    })
    env.account = account
    env.adapter = {
        connect = function()
            return {
                account = account,
                mailbox = 'INBOX',
                uidvalidity = '42'
            }
        end,
        list = function()
            return env.uids
        end,
        fetch = function(conn, uid, req)
            env.fetches[#env.fetches + 1] = uid
            env.last_req = req
            return {
                mailbox = conn.mailbox,
                uid = uid,
                uidvalidity = conn.uidvalidity,
                features = {
                    from = 'x@example.org',
                    subject = SUBJECTS[uid] or ('Facture ' .. uid),
                    message_id = '<id' .. uid .. '@example.org>',
                    headers = {}
                }
            }
        end
    }
    return env
end

local function compile(folder)
    return Rules.compile({
        version = 1,
        rules = {{
            id = 'invoice',
            match = {
                subject_contains = 'facture'
            },
            action = {
                type = 'move',
                folder = folder or 'Factures'
            }
        }}
    })
end

local compiled = compile()

local function run(env, db, apply, extra, account_options)
    local opts = {
        compiled = compiled,
        rules_version = 'v1',
        apply = apply
    }
    for k, v in pairs(extra or {}) do
        opts[k] = v
    end
    return Pipeline.run_account({
        id = 'padawan',
        expunge = account_options and account_options.expunge
    }, env.adapter, Rules, db, opts)
end

local function status_of(db, uid)
    return db:get_decision('padawan', 'INBOX', '42', uid).action_status
end

-- Dry-run puis passage en APPLY avec la même version de règles : l'action doit être rejouée.
local env = new_env({'INBOX', 'Factures'})
local db = Store.open(':memory:')
local s = run(env, db, false)
eq(s.matched, 1, 'dry-run : une décision')
eq(s.unmatched, 1, 'dry-run : un message sans règle')
eq(status_of(db, 1), 'simulated', 'dry-run : statut simulé')
eq(#env.moves, 0, 'dry-run : aucun déplacement')
eq(env.last_req.body, false, 'corps non téléchargé si aucune règle n’en a besoin')

s = run(env, db, false)
eq(s.cached, 2, 'dry-run répété : tout est en cache')
eq(#env.fetches, 2, 'dry-run répété : aucun message relu')

s = run(env, db, true)
eq(s.retried, 1, 'apply : l’action simulée est rejouée')
eq(#env.fetches, 2, 'apply : message non relu')
eq(env.moves[1], 'INBOX:1->Factures', 'apply : message déplacé')
eq(env.expunges[1], true, 'expunge activé par défaut')
eq(options.expunge, true, 'option globale restaurée après déplacement')
eq(status_of(db, 1), 'applied', 'apply : statut appliqué')

s = run(env, db, true)
eq(s.cached, 2, 'apply répété : tout est en cache')
eq(#env.moves, 1, 'apply répété : pas de second déplacement')

-- Action en échec : elle n'est pas considérée comme traitée et est rejouée.
env = new_env({'INBOX'})
db = Store.open(':memory:')
run(env, db, true)
eq(status_of(db, 1), 'failed', 'dossier absent : échec enregistré')
env.folders = {'INBOX', 'Factures'}
s = run(env, db, true)
eq(s.retried, 1, 'échec : action rejouée')
eq(status_of(db, 1), 'applied', 'échec : appliquée au second passage')

-- Changement de version des règles : réévaluation.
env = new_env({'INBOX', 'Factures'})
db = Store.open(':memory:')
run(env, db, false)
run(env, db, false, {
    rules_version = 'v2'
})
eq(#env.fetches, 4, 'nouvelle version des règles : messages réévalués')

-- Une erreur sur un message n'interrompt pas le compte.
env = new_env({'INBOX', 'Factures'})
db = Store.open(':memory:')
local base_fetch = env.adapter.fetch
env.adapter.fetch = function(conn, uid, req)
    if uid == 1 then
        error('boom')
    end
    return base_fetch(conn, uid, req)
end
s = run(env, db, false)
eq(s.errors, 1, 'erreur isolée comptée')
eq(s.unmatched, 1, 'les autres messages sont traités')

-- Mise à jour directe du statut d'action.
db:update_action_status('padawan', 'INBOX', '42', 2, 'failed', 'x')
eq(status_of(db, 2), 'failed', 'update_action_status')

-- Plafond de déplacements : le reste est reporté puis traité au cycle suivant.
env = new_env({'INBOX', 'Factures'}, {1, 3, 4})
db = Store.open(':memory:')
s = run(env, db, true, {
    max_moves = 2
})
eq(#env.moves, 2, 'plafond : deux déplacements seulement')
eq(s.deferred, 1, 'plafond : un message reporté')
eq(status_of(db, 4), 'pending', 'plafond : statut pending')
s = run(env, db, true, {
    max_moves = 2
})
eq(s.retried, 1, 'plafond : le message reporté est traité au cycle suivant')
eq(#env.moves, 3, 'plafond : troisième déplacement')
eq(status_of(db, 4), 'applied', 'plafond : appliqué')

-- La purge peut être désactivée pour un compte sans affecter l'option globale.
env = new_env({'INBOX', 'Factures'}, {1})
db = Store.open(':memory:')
s = run(env, db, true, nil, {
    expunge = false
})
eq(env.expunges[1], false, 'expunge désactivé pour ce compte')
eq(options.expunge, true, 'option globale restaurée après déplacement sans expunge')
eq(status_of(db, 1), 'applied', 'déplacement appliqué sans purge')

-- L'option globale est restaurée même si le déplacement échoue.
env = new_env({'INBOX', 'Factures'}, {1})
env.fail_move = true
db = Store.open(':memory:')
s = run(env, db, true, nil, {
    expunge = false
})
eq(status_of(db, 1), 'failed', 'échec du déplacement enregistré')
eq(options.expunge, true, 'option globale restaurée après erreur de déplacement')

-- Plafond de lecture : reporté sans être perdu.
env = new_env({'INBOX', 'Factures'}, {5, 4, 3})
db = Store.open(':memory:')
s = run(env, db, false, {
    max_fetch = 2
})
eq(#env.fetches, 2, 'lecture plafonnée')
eq(s.deferred, 1, 'lecture plafonnée : un message reporté')
s = run(env, db, false, {
    max_fetch = 2
})
eq(#env.fetches, 3, 'le message reporté est lu au cycle suivant')

-- Dossiers : séparateur différent, UTF-7, création optionnelle.
env = new_env({'INBOX', 'INBOX/Factures'})
db = Store.open(':memory:')
compiled = compile('INBOX.Factures')
run(env, db, true)
eq(env.moves[1], 'INBOX:1->INBOX/Factures', 'séparateur . ou /')

env = new_env({'INBOX', 'Re&AOc-us'})
db = Store.open(':memory:')
compiled = compile('Reçus')
run(env, db, true)
eq(env.moves[1], 'INBOX:1->Re&AOc-us', 'nom de dossier UTF-7')

env = new_env({'INBOX'})
db = Store.open(':memory:')
compiled = compile('Nouveau')
run(env, db, true)
eq(#env.created, 0, 'pas de création par défaut')
eq(status_of(db, 1), 'failed', 'dossier absent sans création')
db = Store.open(':memory:')
run(env, db, true, {
    create_folders = true
})
eq(env.created[1], 'Nouveau', 'dossier créé')
eq(env.moves[1], 'INBOX:1->Nouveau', 'déplacé après création')
compiled = compile()

-- Annulation : un message annulé n'est plus jamais redéplacé, même avec un nouvel UID.
env = new_env({'INBOX', 'Factures'}, {1})
db = Store.open(':memory:')
run(env, db, true)
local rows = db:list_applied('padawan', nil, '2000-01-01')
eq(#rows, 1, 'journal des déplacements')
eq(rows[1].action_folder, 'Factures', 'dossier du journal')
eq(#db:list_applied('padawan', 'autre_regle', '2000-01-01'), 0, 'filtre par règle')
db:mark_undone(rows[1], 'padawan')
eq(status_of(db, 1), 'undone', 'statut annulé')
env.uids = {9}
SUBJECTS[9] = 'Facture revenue'
local fetch9 = env.adapter.fetch
env.adapter.fetch = function(conn, uid, req)
    local m = fetch9(conn, uid, req)
    m.features.message_id = '<id1@example.org>'
    return m
end
run(env, db, true)
eq(#env.moves, 1, 'message annulé non redéplacé')
eq(status_of(db, 9), 'not_required', 'message annulé ignoré')

-- Classification par LLM des messages sans règle.
local Json = require('json')
local Llm = require('llm')

local function llm_reply(category, confidence)
    return Json.encode({
        choices = {{
            message = {
                content = Json.encode({
                    category = category,
                    confidence = confidence,
                    reason = 'test'
                })
            }
        }},
        usage = {
            prompt_tokens = 50,
            completion_tokens = 5
        }
    })
end

local function new_llm(handler)
    local obj
    obj = Llm.new({
        version = 1,
        url = 'http://llm.local/v1/chat/completions',
        models = {'m'},
        categories = {{
            name = 'newsletters',
            folder = 'Newsletters',
            description = 'Lettres d’information'
        }}
    }, {
        http_post = function()
            obj.http_calls = (obj.http_calls or 0) + 1
            return handler()
        end
    })
    return obj
end

env = new_env({'INBOX', 'Factures', 'Newsletters'})
env.text_fetches = 0
env.adapter.fetch_text = function()
    env.text_fetches = env.text_fetches + 1
    return 'corps du message', false
end
db = Store.open(':memory:')
local llm = new_llm(function()
    return 200, llm_reply('newsletters', 0.9)
end)
s = run(env, db, true, {
    llm = llm,
    rules_version = 'v1+llm'
})
eq(env.text_fetches, 1, 'texte chargé seulement pour le message sans règle')
eq(llm.http_calls, 1, 'un seul appel : le message avec règle n’est pas envoyé')
eq(status_of(db, 1), 'applied', 'la règle reste prioritaire')
eq(status_of(db, 2), 'suggested', 'proposition du LLM non appliquée')
eq(#env.moves, 1, 'aucun déplacement LLM tant que llm.apply est faux')
eq(db:get_decision('padawan', 'INBOX', '42', 2).source, 'llm', 'source llm')

s = run(env, db, true, {
    llm = llm,
    rules_version = 'v1+llm'
})
eq(s.cached, 2, 'proposition en cache')
eq(llm.http_calls, 1, 'aucun nouvel appel')

llm.apply = true
s = run(env, db, true, {
    llm = llm,
    rules_version = 'v1+llm'
})
eq(s.retried, 1, 'llm.apply activé : la proposition est exécutée')
eq(env.moves[2], 'INBOX:2->Newsletters', 'déplacement décidé par le LLM')
eq(status_of(db, 2), 'applied', 'statut appliqué')

-- Nouvelle version des règles : réévaluation sans nouvel appel réseau (cache LLM par Message-ID)
s = run(env, db, true, {
    llm = llm,
    rules_version = 'v2+llm'
})
eq(llm.http_calls, 1, 'cache LLM réutilisé')
eq(llm.stats.cached >= 1, true, 'résultat servi par le cache')

-- Incertain : le message reste sans classement
env = new_env({'INBOX', 'Factures', 'Newsletters'}, {2})
env.adapter.fetch_text = function()
    return 'corps', false
end
db = Store.open(':memory:')
llm = new_llm(function()
    return 200, llm_reply('', 0.2)
end)
run(env, db, true, {
    llm = llm
})
eq(status_of(db, 2), 'not_required', 'LLM incertain : pas d’action')

-- LLM indisponible : aucune décision enregistrée, le message est reclassé au cycle suivant
env = new_env({'INBOX', 'Factures', 'Newsletters'}, {2})
env.adapter.fetch_text = function()
    return 'corps', false
end
db = Store.open(':memory:')
local up = false
llm = new_llm(function()
    if up then
        return 200, llm_reply('newsletters', 0.9)
    end
    return 503, 'indisponible'
end)
s = run(env, db, true, {
    llm = llm
})
eq(s.llm_deferred, 1, 'message reporté')
eq(db:get_decision('padawan', 'INBOX', '42', 2), nil, 'pas de décision enregistrée')
up = true
llm.failures_in_a_row = 0
s = run(env, db, true, {
    llm = llm
})
eq(status_of(db, 2), 'suggested', 'reclassé au cycle suivant')

-- Compte exclu du LLM
env = new_env({'INBOX', 'Factures', 'Newsletters'}, {2})
db = Store.open(':memory:')
llm = new_llm(function()
    return 200, llm_reply('newsletters', 0.9)
end)
Pipeline.run_account({
    id = 'padawan',
    llm = false
}, env.adapter, Rules, db, {
    compiled = compiled,
    rules_version = 'v1',
    apply = true,
    llm = llm
})
eq(llm.http_calls, nil, 'compte avec llm: false jamais envoyé au LLM')
eq(status_of(db, 2), 'not_required', 'décision sans LLM')

-- Contexte des messages stocké en base (désactivable) et migration d'une ancienne base.
env = new_env({'INBOX', 'Factures'}, {2})
db = Store.open(':memory:')
run(env, db, false)
local ctx = db:load_cache('padawan', 'INBOX', '42')
local row
for r in db.db:nrows("SELECT subject, from_addr, advisories FROM message_decisions WHERE uid=2") do
    row = r
end
eq(row.subject, 'Bonjour', 'sujet stocké')
eq(row.from_addr, 'x@example.org', 'expéditeur stocké')
db = Store.open(':memory:')
run(env, db, false, {
    store_headers = false
})
for r in db.db:nrows("SELECT subject, from_addr FROM message_decisions WHERE uid=2") do
    row = r
end
eq(row.subject, nil, 'sujet non stocké si désactivé')

local sqlite3 = require('lsqlite3')
local legacy_path = os.tmpname()
local legacy = sqlite3.open(legacy_path)
legacy:exec([[CREATE TABLE message_decisions(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT NOT NULL, mailbox TEXT NOT NULL, uidvalidity TEXT NOT NULL, uid INTEGER NOT NULL, message_id TEXT, decision_source TEXT NOT NULL, decision TEXT NOT NULL, rule_id TEXT, confidence REAL, rules_version TEXT NOT NULL, processed_at TEXT NOT NULL,action_type TEXT, action_folder TEXT, action_status TEXT NOT NULL DEFAULT 'not_required', action_message TEXT, UNIQUE(account_id,mailbox,uidvalidity,uid));
INSERT INTO message_decisions(account_id,mailbox,uidvalidity,uid,decision_source,decision,rules_version,processed_at) VALUES('a','INBOX','1',1,'rules','none','v','2026-01-01T00:00:00Z');]])
legacy:close()
db = Store.open(legacy_path)
local migrated
for r in db.db:nrows("SELECT subject, reason FROM message_decisions") do
    migrated = r
end
eq(migrated ~= nil, true, 'anciennes décisions conservées après migration')
db:close()
os.remove(legacy_path)
os.remove(legacy_path .. '-wal')
os.remove(legacy_path .. '-shm')

-- Backoff par compte.
db = Store.open(':memory:')
eq(db:account_ready('a', 1000), true, 'compte inconnu prêt')
local n, delay = db:record_account_failure('a', 'err', 600, 3600, 1000)
eq(n * 100000 + delay, 100600, 'premier échec : intervalle')
n, delay = db:record_account_failure('a', 'err', 600, 3600, 1000)
eq(delay, 1200, 'second échec : doublé')
db:record_account_failure('a', 'err', 600, 3600, 1000)
n, delay = db:record_account_failure('a', 'err', 600, 3600, 1000)
eq(delay, 3600, 'plafonné')
eq(db:account_ready('a', 1000 + 3599), false, 'compte en pause')
eq(db:account_ready('a', 1000 + 3600), true, 'compte de nouveau prêt')
db:record_account_success('a', 5000)
local _, failures = db:account_ready('a', 5000)
eq(failures, 0, 'succès : compteur remis à zéro')

-- Purge et préchargement du cache.
env = new_env({'INBOX', 'Factures'})
db = Store.open(':memory:')
run(env, db, false)
eq(db:load_cache('padawan', 'INBOX', '42')[1].action_status, 'simulated', 'load_cache')
local d, l = db:purge(90, 30, os.time() + 40 * 86400)
eq(d, 0, 'purge : décisions récentes conservées')
eq(l > 0, true, 'purge : journaux anciens supprimés')
d = db:purge(90, 30, os.time() + 100 * 86400)
eq(d, 2, 'purge : décisions anciennes supprimées')

-- Besoins des règles.
local heavy = Rules.compile({
    version = 1,
    rules = {{
        id = 'r',
        match = {
            all = {{
                has_attachment = true
            }, {
                ['not'] = {
                    body_contains = 'x'
                }
            }}
        },
        action = {
            type = 'none'
        }
    }}
})
local req = Rules.requirements(heavy)
eq(req.body and req.structure, true, 'requirements imbriquées')

-- Empreinte des règles : stable, et sensible au contenu.
eq(Rules.fingerprint(compile('A')), Rules.fingerprint(compile('A')), 'empreinte stable')
assert(Rules.fingerprint(compile('A')) ~= Rules.fingerprint(compile('B')), 'empreinte sensible au contenu')

-- Analyse de la réponse STATUS.
eq(RealAdapter.parse_uidvalidity('* OK hi\r\n* STATUS "INBOX" (UIDVALIDITY 1584920134)\r\na2 OK done\r\n'),
    '1584920134', 'UIDVALIDITY extrait')
eq(RealAdapter.parse_uidvalidity('a1 NO login failed\r\n'), nil, 'UIDVALIDITY absent')

print('OK - tests du pipeline')
