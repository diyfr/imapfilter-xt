-- Entry point executed by IMAPFilter. Dry-run unless MAILFILTER_APPLY=true.
local root = os.getenv('MAILFILTER_ROOT') or '.'
package.path = root .. '/src/?.lua;' .. package.path
local lyaml = require('lyaml')
local Rules = require('rules')
local Store = require('store')
local Adapter = require('imapfilter_adapter')
local Pipeline = require('pipeline')
local Llm = require('llm')

local function env_number(name, default)
    local value = tonumber(os.getenv(name))
    if value == nil then
        return default
    end
    return value
end

-- Sécurité : aucune action sans activation explicite.
local apply_enabled = os.getenv('MAILFILTER_APPLY') == 'true'
local interval = env_number('MAILFILTER_INTERVAL', 600)
local backoff_max = env_number('MAILFILTER_BACKOFF_MAX', 3600)
local max_moves = env_number('MAILFILTER_MAX_MOVES', 200)
local max_fetch = env_number('MAILFILTER_MAX_FETCH', 500)
local retention_days = env_number('MAILFILTER_RETENTION_DAYS', 90)
local log_retention_days = env_number('MAILFILTER_LOG_RETENTION_DAYS', 30)
local create_folders = os.getenv('MAILFILTER_CREATE_FOLDERS') == 'true'
local store_headers = os.getenv('MAILFILTER_STORE_HEADERS') ~= 'false'

if apply_enabled then
    print('[mailfilter] MODE APPLY : actions IMAP autorisées (max ' .. (max_moves > 0 and max_moves or 'illimité') ..
        ' déplacements par compte et par cycle)')
else
    print('[mailfilter] MODE DRY-RUN : aucune modification IMAP')
end

local function read(path)
    local f = assert(io.open(path, 'r'))
    local s = f:read('*a')
    f:close()
    return s
end

local accounts_doc = lyaml.load(read(os.getenv('MAILFILTER_ACCOUNTS') or root .. '/config/accounts.yaml'))
local rules_path = os.getenv('MAILFILTER_RULES') or root .. '/config/rules.yaml'
local rules_doc = lyaml.load(read(rules_path))
assert(type(accounts_doc) == 'table' and accounts_doc.version == 1 and type(accounts_doc.accounts) == 'table',
    'accounts.yaml invalide')
local compiled = Rules.compile(rules_doc)

-- Classification par LLM des messages sans règle (facultative : config/llm.yaml, ou MAILFILTER_LLM).
local llm
local llm_file = io.open(os.getenv('MAILFILTER_LLM') or root .. '/config/llm.yaml', 'r')
if llm_file then
    local raw = llm_file:read('*a')
    llm_file:close()
    local ok, result = pcall(function()
        local doc = lyaml.load(raw)
        if type(doc) == 'table' and doc.enabled == false then
            return nil
        end
        return Llm.new(doc)
    end)
    if ok then
        llm = result
    else
        io.stderr:write('[mailfilter] LLM désactivé : ', tostring(result), '\n')
    end
end
if llm then
    print(string.format('[mailfilter] LLM actif : %s (%s, %d catégorie(s), %s)', table.concat(llm.models, ' > '),
        llm.url, #llm.categories, llm.apply and 'application des propositions' or 'propositions seulement'))
end

-- La configuration du LLM fait partie de la version : la modifier reclasse les messages restés sans règle.
local rules_version = (os.getenv('MAILFILTER_RULES_VERSION') or Rules.fingerprint(compiled)) ..
    (llm and ('+' .. llm.config_hash) or '')
local db_path = os.getenv('MAILFILTER_DB') or root .. '/data/mailfilter.sqlite3'
local status_path = os.getenv('MAILFILTER_STATUS_FILE') or (db_path:match('^(.*)[/\\][^/\\]*$') or '.') .. '/last_run'
local db = Store.open(db_path)

local ok_count, fail_count, skipped_count = 0, 0, 0
for _, cfg in ipairs(accounts_doc.accounts) do
    local ready, failures, retry_at, last_error = db:account_ready(cfg.id)
    if not ready then
        skipped_count = skipped_count + 1
        print(string.format('[%s] en pause après %d échec(s), prochaine tentative dans %ds (%s)', cfg.id, failures,
            retry_at - os.time(), tostring(last_error)))
    else
        local ok, stats = pcall(Pipeline.run_account, cfg, Adapter, Rules, db, {
            compiled = compiled,
            rules_version = rules_version,
            apply = apply_enabled,
            max_moves = max_moves > 0 and max_moves or nil,
            max_fetch = max_fetch > 0 and max_fetch or nil,
            create_folders = create_folders,
            store_headers = store_headers,
            llm = llm
        })
        if ok then
            ok_count = ok_count + 1
            db:record_account_success(cfg.id)
            print(string.format(
                '[%s] vus=%d cache=%d décisions=%d sans-règle=%d rejoués=%d reportés=%d erreurs=%d', cfg.id,
                stats.seen, stats.cached, stats.matched, stats.unmatched, stats.retried, stats.deferred,
                stats.errors))
            if stats.llm_deferred > 0 then
                print(string.format('[%s] %d message(s) à reclasser par le LLM au prochain cycle', cfg.id,
                    stats.llm_deferred))
            end
        else
            fail_count = fail_count + 1
            local count, delay = db:record_account_failure(cfg.id, stats, interval, backoff_max)
            db:log(cfg.id, cfg.mailbox or 'INBOX', nil, 'ERROR', 'account_failed', tostring(stats))
            io.stderr:write('[', cfg.id, '] ERREUR: ', tostring(stats), ' (échec n°', count, ', pause de ', delay,
                's)\n')
        end
    end
end

local purged_decisions, purged_logs = db:purge(retention_days, log_retention_days)
if llm then
    local st = llm.stats
    print(string.format('[mailfilter] LLM : %d appel(s), %d en cache, %d échec(s), %d jetons envoyés, %d reçus',
        st.calls, st.cached, st.failures, st.tokens_in, st.tokens_out))
end
if purged_decisions + purged_logs > 0 then
    print(string.format('[mailfilter] purge : %d décisions, %d journaux', purged_decisions, purged_logs))
end
db:close()

-- Lu par le HEALTHCHECK : horodatage, comptes réussis, en échec, en pause.
local status = io.open(status_path, 'w')
if status then
    status:write(string.format('%d %d %d %d\n', os.time(), ok_count, fail_count, skipped_count))
    status:close()
end
