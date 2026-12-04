local sqlite3 = require('lsqlite3')
local M = {};
M.__index = M
local schema = [[
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;
CREATE TABLE IF NOT EXISTS accounts(id TEXT PRIMARY KEY, server TEXT NOT NULL, username TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS rules(id INTEGER PRIMARY KEY AUTOINCREMENT, version TEXT NOT NULL, loaded_at TEXT NOT NULL, source_path TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS message_decisions(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT NOT NULL, mailbox TEXT NOT NULL, uidvalidity TEXT NOT NULL, uid INTEGER NOT NULL, message_id TEXT, decision_source TEXT NOT NULL, decision TEXT NOT NULL, rule_id TEXT, confidence REAL, rules_version TEXT NOT NULL, processed_at TEXT NOT NULL,action_type TEXT, action_folder TEXT, action_status TEXT NOT NULL DEFAULT 'not_required', action_message TEXT, UNIQUE(account_id,mailbox,uidvalidity,uid));
CREATE INDEX IF NOT EXISTS idx_decisions_account_processed ON message_decisions(account_id,processed_at);
CREATE INDEX IF NOT EXISTS idx_decisions_message_key ON message_decisions(account_id,mailbox,uidvalidity,uid);
CREATE TABLE IF NOT EXISTS processing_logs(id INTEGER PRIMARY KEY AUTOINCREMENT, account_id TEXT, mailbox TEXT, uid INTEGER, level TEXT NOT NULL, event TEXT NOT NULL, details TEXT, created_at TEXT NOT NULL);
]]
function M.open(path)
    local db = sqlite3.open(path);
    assert(db, 'Impossible d’ouvrir SQLite : ' .. path)
    assert(db:exec(schema) == sqlite3.OK, 'Erreur création schéma SQLite')
    return setmetatable({
        db = db
    }, M)
end
function M:close()
    self.db:close()
end
function M:log(account, mailbox, uid, level, event, details)
    local s = self.db:prepare(
        'INSERT INTO processing_logs(account_id,mailbox,uid,level,event,details,created_at) VALUES(?,?,?,?,?,?,?)')
    s:bind_values(account, mailbox, uid, level, event, details, os.date('!%Y-%m-%dT%H:%M:%SZ'));
    s:step();
    s:finalize()
end
function M:get_decision(a, m, uv, uid)
    local s = self.db:prepare(
        'SELECT decision_source,decision,rule_id,rules_version, action_type, action_folder, action_status, action_message FROM message_decisions WHERE account_id=? AND mailbox=? AND uidvalidity=? AND uid=?')
    s:bind_values(a, m, tostring(uv), uid);
    local row
    if s:step() == sqlite3.ROW then
        row = {
            source = s:get_value(0),
            decision = s:get_value(1),
            rule_id = s:get_value(2),
            rules_version = s:get_value(3),
            action = s:get_value(5) and {
                type = s:get_value(4),
                folder = s:get_value(5)
            } or nil,
            action_status = s:get_value(6),
            action_message = s:get_value(7)
        }
    end
    s:finalize();
    return row
end
function M:save_decision(d)
    local action_type = d.action and d.action.type or nil
    local action_folder = d.action and d.action.folder or nil

    local action_status = d.action_status or (d.decision == 'none' and 'not_required' or 'pending')
    local s = self.db:prepare([[
        INSERT INTO message_decisions (
            account_id, mailbox, uidvalidity, uid, message_id,
            decision_source, decision, rule_id, confidence,
            rules_version, processed_at,
            action_type, action_folder, action_status, action_message
        )
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)

        ON CONFLICT(account_id, mailbox, uidvalidity, uid)
        DO UPDATE SET
            message_id = excluded.message_id,
            decision_source = excluded.decision_source,
            decision = excluded.decision,
            rule_id = excluded.rule_id,
            rules_version = excluded.rules_version,
            processed_at = excluded.processed_at,
            action_type = excluded.action_type,
            action_folder = excluded.action_folder,
            action_status = excluded.action_status,
            action_message = excluded.action_message
    ]])
    s:bind_values(d.account_id, d.mailbox, tostring(d.uidvalidity), d.uid, d.message_id, d.source, d.decision,
        d.rule_id, nil, d.rules_version, os.date('!%Y-%m-%dT%H:%M:%SZ'), action_type, action_folder, action_status,
        d.action_message)
    local rc = s:step();
    s:finalize();
    assert(rc == sqlite3.DONE, 'Erreur écriture décision SQLite')
end

function M:update_action_status(account, mailbox, uidvalidity, uid, status, message)
    local s = prepare(self.db, [[
        UPDATE message_decisions
        SET action_status = ?,
            action_message = ?
        WHERE account_id = ?
          AND mailbox = ?
          AND uidvalidity = ?
          AND uid = ?
    ]])

    s:bind_values(status, message, account, mailbox, tostring(uidvalidity), uid)

    local rc = s:step()
    s:finalize()

    assert(rc == sqlite3.DONE, 'Erreur mise à jour statut action SQLite : ' .. self.db:errmsg())
end
return M
