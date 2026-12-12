-- Annule les déplacements effectués par MailFilter (retour dans la boîte d'origine).
-- Usage : MAILFILTER_UNDO_ACCOUNT=padawan MAILFILTER_UNDO_SINCE=2026-12-09 [MAILFILTER_UNDO_RULE=known_newsletter] \
--         [MAILFILTER_APPLY=true] imapfilter -c bin/undo.lua
-- Sans MAILFILTER_APPLY=true, affiche seulement ce qui serait annulé. Les messages annulés ne sont plus jamais redéplacés.
local root = os.getenv('MAILFILTER_ROOT') or '.'
package.path = root .. '/src/?.lua;' .. package.path
local lyaml = require('lyaml')
local Store = require('store')
local Adapter = require('imapfilter_adapter')
local Actions = require('actions')

local account_id = assert(os.getenv('MAILFILTER_UNDO_ACCOUNT'), 'MAILFILTER_UNDO_ACCOUNT manquant')
local since = assert(os.getenv('MAILFILTER_UNDO_SINCE'), 'MAILFILTER_UNDO_SINCE manquant (ex. 2026-12-09)')
local rule_id = os.getenv('MAILFILTER_UNDO_RULE')
local apply = os.getenv('MAILFILTER_APPLY') == 'true'

local f = assert(io.open(os.getenv('MAILFILTER_ACCOUNTS') or root .. '/config/accounts.yaml', 'r'))
local accounts_doc = lyaml.load(f:read('*a'))
f:close()

local cfg
for _, candidate in ipairs(accounts_doc.accounts) do
    if candidate.id == account_id then
        cfg = candidate
    end
end
assert(cfg, 'Compte introuvable : ' .. account_id)

local db = Store.open(os.getenv('MAILFILTER_DB') or root .. '/data/mailfilter.sqlite3')
local conn = Adapter.connect(cfg)
local rows = db:list_applied(account_id, rule_id, since)
print(string.format('[undo] %d déplacement(s) à examiner (%s)', #rows, apply and 'APPLY' or 'DRY-RUN'))

local restored, skipped = 0, 0
for _, row in ipairs(rows) do
    local ok, err = pcall(function()
        local id = row.message_id or ''
        if id == '' or id:find('["\\]') then
            skipped = skipped + 1
            print('[undo] ignoré (Message-ID absent ou non recherchable) UID ' .. tostring(row.uid))
            return
        end
        local folder = Actions.resolve_folder(conn, row.action_folder, false)
        if not folder then
            skipped = skipped + 1
            print('[undo] ignoré (dossier introuvable) : ' .. tostring(row.action_folder))
            return
        end
        local destination = conn.account[folder]
        local found = destination:contain_field('message-id', id)
        if #found ~= 1 then
            skipped = skipped + 1
            print(string.format('[undo] ignoré (%d résultat(s) pour %s dans %s)', #found, id, folder))
            return
        end
        print(string.format('[undo] %s : %s -> %s', id, folder, row.mailbox))
        if apply then
            if not Actions.with_expunge(cfg.expunge, function()
                return found:move_messages(conn.account[row.mailbox])
            end) then
                error('déplacement impossible')
            end
            db:mark_undone(row, account_id)
        end
        restored = restored + 1
    end)
    if not ok then
        skipped = skipped + 1
        io.stderr:write('[undo] ERREUR UID ', tostring(row.uid), ' : ', tostring(err), '\n')
    end
end

print(string.format('[undo] %d %s, %d ignoré(s)', restored, apply and 'restauré(s)' or 'à restaurer', skipped))
db:close()
