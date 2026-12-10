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
CREATE TABLE IF NOT EXISTS account_state(account_id TEXT PRIMARY KEY, failures INTEGER NOT NULL DEFAULT 0, next_retry_at INTEGER NOT NULL DEFAULT 0, last_success_at INTEGER, last_error TEXT);
CREATE TABLE IF NOT EXISTS undone_messages(account_id TEXT NOT NULL, message_id TEXT NOT NULL, undone_at TEXT NOT NULL, PRIMARY KEY(account_id,message_id));
CREATE INDEX IF NOT EXISTS idx_decisions_processed ON message_decisions(processed_at);
CREATE INDEX IF NOT EXISTS idx_logs_created ON processing_logs(created_at);
CREATE TABLE IF NOT EXISTS llm_cache(config_hash TEXT NOT NULL, message_id TEXT NOT NULL, model TEXT, category TEXT NOT NULL, confidence REAL, reason TEXT, tokens_in INTEGER, tokens_out INTEGER, created_at TEXT NOT NULL, PRIMARY KEY(config_hash,message_id));
CREATE INDEX IF NOT EXISTS idx_decisions_message_id ON message_decisions(message_id);
CREATE INDEX IF NOT EXISTS idx_logs_message ON processing_logs(account_id,mailbox,uid);
]]

-- Colonnes de contexte ajoutées après la première version du schéma (migration des bases existantes).
local EXTRA_COLUMNS = {{'from_addr', 'TEXT'}, {'to_addr', 'TEXT'}, {'subject', 'TEXT'}, {'msg_date', 'TEXT'},
                       {'reason', 'TEXT'}, {'advisories', 'TEXT'}}

local function ensure_columns(db)
    local have = {}
    for row in db:nrows('PRAGMA table_info(message_decisions)') do
        have[row.name] = true
    end
    for _, column in ipairs(EXTRA_COLUMNS) do
        if not have[column[1]] then
            assert(db:exec('ALTER TABLE message_decisions ADD COLUMN ' .. column[1] .. ' ' .. column[2]) ==
                sqlite3.OK, 'Migration SQLite impossible : ' .. column[1])
        end
    end
end

function M.open(path)
    local db = sqlite3.open(path);
    assert(db, 'Impossible d’ouvrir SQLite : ' .. path)
    db:busy_timeout(5000)
    assert(db:exec(schema) == sqlite3.OK, 'Erreur création schéma SQLite')
    ensure_columns(db)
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
            action_type, action_folder, action_status, action_message,
            from_addr, to_addr, subject, msg_date, reason, advisories
        )
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)

        ON CONFLICT(account_id, mailbox, uidvalidity, uid)
        DO UPDATE SET
            message_id = excluded.message_id,
            decision_source = excluded.decision_source,
            decision = excluded.decision,
            rule_id = excluded.rule_id,
            confidence = excluded.confidence,
            rules_version = excluded.rules_version,
            processed_at = excluded.processed_at,
            action_type = excluded.action_type,
            action_folder = excluded.action_folder,
            action_status = excluded.action_status,
            action_message = excluded.action_message,
            from_addr = excluded.from_addr,
            to_addr = excluded.to_addr,
            subject = excluded.subject,
            msg_date = excluded.msg_date,
            reason = excluded.reason,
            advisories = excluded.advisories
    ]])
    s:bind_values(d.account_id, d.mailbox, tostring(d.uidvalidity), d.uid, d.message_id, d.source, d.decision,
        d.rule_id, d.confidence, d.rules_version, os.date('!%Y-%m-%dT%H:%M:%SZ'), action_type, action_folder, action_status,
        d.action_message, d.from_addr, d.to_addr, d.subject, d.msg_date, d.reason, d.advisories)
    local rc = s:step();
    s:finalize();
    assert(rc == sqlite3.DONE, 'Erreur écriture décision SQLite')
end

function M:update_action_status(account, mailbox, uidvalidity, uid, status, message)
    local s = self.db:prepare([[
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

local function iso(ts)
    return os.date('!%Y-%m-%dT%H:%M:%SZ', ts)
end

function M:run(sql, ...)
    local s = self.db:prepare(sql)
    assert(s, 'Erreur SQL : ' .. self.db:errmsg())
    s:bind_values(...)
    local rc = s:step()
    s:finalize()
    assert(rc == sqlite3.DONE, 'Erreur SQL : ' .. self.db:errmsg())
    return self.db:changes()
end

-- Charge en une requête toutes les décisions connues d'une boîte (uid -> décision).
function M:load_cache(account, mailbox, uidvalidity)
    local s = self.db:prepare(
        'SELECT uid, decision, rule_id, rules_version, action_type, action_folder, action_status FROM message_decisions WHERE account_id=? AND mailbox=? AND uidvalidity=?')
    s:bind_values(account, mailbox, tostring(uidvalidity))
    local cache = {}
    for row in s:nrows() do
        cache[row.uid] = {
            decision = row.decision,
            rule_id = row.rule_id,
            rules_version = row.rules_version,
            action = row.action_folder and {
                type = row.action_type,
                folder = row.action_folder
            } or nil,
            action_status = row.action_status
        }
    end
    s:finalize()
    return cache
end

-- Supprime les décisions et journaux plus anciens que la rétention (en jours).
function M:purge(decision_days, log_days, now)
    now = now or os.time()
    local decisions = self:run('DELETE FROM message_decisions WHERE processed_at < ?', iso(now - decision_days * 86400))
    local logs = self:run('DELETE FROM processing_logs WHERE created_at < ?', iso(now - log_days * 86400))
    self:run('DELETE FROM llm_cache WHERE created_at < ?', iso(now - decision_days * 86400))
    return decisions, logs
end

function M:list_applied(account, rule_id, since)
    local s = self.db:prepare([[
        SELECT uid, mailbox, uidvalidity, message_id, action_folder, rule_id FROM message_decisions
        WHERE account_id=? AND action_status='applied' AND processed_at>=? AND (? IS NULL OR rule_id=?)
        ORDER BY id]])
    s:bind_values(account, since, rule_id, rule_id)
    local rows = {}
    for row in s:nrows() do
        rows[#rows + 1] = row
    end
    s:finalize()
    return rows
end

-- Un message annulé par l'utilisateur ne doit plus être déplacé (son UID a changé en revenant dans la boîte).
function M:mark_undone(row, account)
    self:run(
        "UPDATE message_decisions SET action_status='undone' WHERE account_id=? AND mailbox=? AND uidvalidity=? AND uid=?",
        account, row.mailbox, tostring(row.uidvalidity), row.uid)
    if row.message_id and row.message_id ~= '' then
        self:run('INSERT OR REPLACE INTO undone_messages(account_id,message_id,undone_at) VALUES(?,?,?)', account,
            row.message_id, iso(os.time()))
    end
end

function M:is_undone(account, message_id)
    if not message_id or message_id == '' then
        return false
    end
    local s = self.db:prepare('SELECT 1 FROM undone_messages WHERE account_id=? AND message_id=?')
    s:bind_values(account, message_id)
    local found = s:step() == sqlite3.ROW
    s:finalize()
    return found
end

function M:llm_lookup(config_hash, message_id)
    local s = self.db:prepare(
        'SELECT category, confidence, reason, model, tokens_in, tokens_out FROM llm_cache WHERE config_hash=? AND message_id=?')
    s:bind_values(config_hash, message_id)
    local row
    if s:step() == sqlite3.ROW then
        row = {
            category = s:get_value(0),
            confidence = s:get_value(1) or 0,
            reason = s:get_value(2) or '',
            model = s:get_value(3),
            tokens_in = s:get_value(4) or 0,
            tokens_out = s:get_value(5) or 0
        }
    end
    s:finalize()
    return row
end

function M:llm_store(config_hash, message_id, verdict)
    self:run(
        'INSERT OR REPLACE INTO llm_cache(config_hash,message_id,model,category,confidence,reason,tokens_in,tokens_out,created_at) VALUES(?,?,?,?,?,?,?,?,?)',
        config_hash, message_id, verdict.model, verdict.category, verdict.confidence, verdict.reason,
        verdict.tokens_in or 0, verdict.tokens_out or 0, iso(os.time()))
end

-- Retourne (true) si le compte peut être traité maintenant, sinon (false, échecs, prochaine tentative, erreur).
function M:account_ready(account, now)
    local s = self.db:prepare('SELECT failures, next_retry_at, last_error FROM account_state WHERE account_id=?')
    s:bind_values(account)
    local ready, failures, retry, err = true, 0, 0, nil
    if s:step() == sqlite3.ROW then
        failures, retry, err = s:get_value(0), s:get_value(1), s:get_value(2)
        ready = (now or os.time()) >= retry
    end
    s:finalize()
    return ready, failures, retry, err
end

function M:record_account_success(account, now)
    self:run([[INSERT INTO account_state(account_id,failures,next_retry_at,last_success_at,last_error) VALUES(?,0,0,?,NULL)
        ON CONFLICT(account_id) DO UPDATE SET failures=0,next_retry_at=0,last_success_at=excluded.last_success_at,last_error=NULL]],
        account, now or os.time())
end

-- Backoff exponentiel par compte : interval, 2*interval, 4*interval... plafonné à max_delay (secondes).
function M:record_account_failure(account, err, interval, max_delay, now)
    now = now or os.time()
    local _, failures = self:account_ready(account, now)
    failures = failures + 1
    local delay = math.min(interval * 2 ^ (failures - 1), max_delay)
    delay = math.floor(delay)
    self:run([[INSERT INTO account_state(account_id,failures,next_retry_at,last_error) VALUES(?,?,?,?)
        ON CONFLICT(account_id) DO UPDATE SET failures=excluded.failures,next_retry_at=excluded.next_retry_at,last_error=excluded.last_error]],
        account, failures, now + delay, tostring(err))
    return failures, delay
end

return M
