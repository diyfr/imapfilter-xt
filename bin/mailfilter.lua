-- Entry point executed by IMAPFilter. Observation-only: no IMAP write operation.
local root = os.getenv('MAILFILTER_ROOT') or '.'
package.path = root .. '/src/?.lua;' .. package.path
local lyaml = require('lyaml')
local Rules = require('rules');
local Store = require('store');
local Adapter = require('imapfilter_adapter');
local Pipeline = require('pipeline')

-- Sécurité : aucune action sans activation explicite.
local apply_enabled = os.getenv('MAILFILTER_APPLY') == 'true'

if apply_enabled then
    print('[mailfilter] MODE APPLY : actions IMAP autorisées')
else
    print('[mailfilter] MODE DRY-RUN : aucune modification IMAP')
end

local function read(path)
    local f = assert(io.open(path, 'r'));
    local s = f:read('*a');
    f:close();
    return s
end
local function load_yaml(path)
    return lyaml.load(read(path))
end
local accounts_doc = load_yaml(os.getenv('MAILFILTER_ACCOUNTS') or root .. '/config/accounts.yaml')
local rules_path = os.getenv('MAILFILTER_RULES') or root .. '/config/family.yaml'
local rules_raw = read(rules_path)
local rules_doc = lyaml.load(rules_raw)
assert(type(accounts_doc) == 'table' and accounts_doc.version == 1 and type(accounts_doc.accounts) == 'table',
    'accounts.yaml invalide')
local compiled = Rules.compile(rules_doc)
local function fingerprint(s)
    local h = 2166136261
    for i = 1, #s do
        h = (h * 16777619 + s:byte(i)) % 4294967291
    end
    return string.format('%08x', h)
end
local rules_version = os.getenv('MAILFILTER_RULES_VERSION') or fingerprint(rules_raw)
local db = Store.open(os.getenv('MAILFILTER_DB') or root .. '/data/mailfilter.sqlite3')
for _, cfg in ipairs(accounts_doc.accounts) do
    local ok, stats = pcall(Pipeline.run_account, cfg, Adapter, Rules, db, {
        compiled = compiled,
        rules_version = rules_version,
        apply = apply_enabled
    })
    if ok then
        print(string.format('[%s] vus=%d cache=%d décisions=%d sans-règle=%d', cfg.id, stats.seen, stats.cached,
            stats.matched, stats.unmatched))
    else
        db:log(cfg.id, cfg.mailbox or 'INBOX', nil, 'ERROR', 'account_failed', tostring(stats));
        io.stderr:write('[', cfg.id, '] ERREUR: ', tostring(stats), '\n')
    end
end
db:close()
