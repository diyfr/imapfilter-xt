local M = {}
local U = require('util')
local Actions = require('actions')

-- Statuts d'action qui ne nécessitent plus aucun traitement.
-- 'suggested' : proposition du LLM non appliquée (llm.apply = false) ; elle est exécutée si l'application est activée ensuite.
local function is_done(status, apply, llm_apply)
    return status == 'applied' or status == 'skipped' or status == 'not_required' or status == 'undone' or
        (status == 'simulated' and not apply) or (status == 'suggested' and not llm_apply)
end

-- opts : compiled, rules_version, apply, max_moves (déplacements par exécution), max_fetch (messages lus par exécution),
--        create_folders, llm (classifieur pour les messages sans règle)
function M.run_account(cfg, adapter, rules, store, opts)
    opts = opts or {}
    local apply = opts.apply == true
    local llm = cfg.llm ~= false and opts.llm or nil
    local llm_apply = llm ~= nil and llm.apply == true
    local conn = adapter.connect(cfg)
    local req = rules.requirements(opts.compiled)
    local cache = store:load_cache(cfg.id, conn.mailbox, conn.uidvalidity)
    local moves, fetched, limit_logged = 0, 0, false
    local llm_failure_logged = false
    local stats = {
        seen = 0,
        cached = 0,
        matched = 0,
        unmatched = 0,
        retried = 0,
        errors = 0,
        deferred = 0,
        llm_deferred = 0
    }

    -- Verdict du LLM pour un message sans règle, ou nil si le classement doit être retenté plus tard.
    local function classify_with_llm(msg, uid)
        local features = msg.features
        local function load_body()
            if not req.body then
                local body, attachment = adapter.fetch_text(conn, uid)
                features.body = body
                features.has_attachment = features.has_attachment or attachment == true
            end
        end
        local verdict, reason = llm:classify(features, store, load_body)
        if not verdict and not llm_failure_logged then
            llm_failure_logged = true
            store:log(cfg.id, msg.mailbox, uid, 'WARN', 'llm_unavailable', tostring(reason))
        end
        return verdict
    end

    local function llm_result(verdict)
        if verdict.category == '' then
            return {
                decision = 'none',
                action = {
                    type = 'none'
                },
                source = 'llm',
                confidence = verdict.confidence,
                reason = verdict.reason,
                advisories = {}
            }
        end
        return {
            decision = verdict.entry.action,
            action = {
                type = verdict.entry.action,
                folder = verdict.entry.folder
            },
            source = 'llm',
            rule_id = 'llm:' .. verdict.category,
            confidence = verdict.confidence,
            reason = verdict.reason,
            advisories = {}
        }
    end

    local function run_action(msg, decision, action, rule_id)
        local action_result
        if apply and opts.max_moves and moves >= opts.max_moves then
            action_result = {
                status = 'pending',
                message = 'Plafond de déplacements atteint (' .. opts.max_moves .. ')'
            }
            if not limit_logged then
                limit_logged = true
                store:log(cfg.id, msg.mailbox, nil, 'WARN', 'max_moves', action_result.message)
            end
        else
            action_result = Actions.execute(conn, msg, action, {
                apply = apply,
                create_folders = opts.create_folders or cfg.create_folders == true,
                expunge = cfg.expunge ~= false
            })
            if action_result.status == 'applied' then
                moves = moves + 1
            end
        end
        store:log(cfg.id, msg.mailbox, msg.uid, action_result.status == 'failed' and 'WARN' or 'INFO', 'action',
            'decision=' .. decision .. '; status=' .. tostring(action_result.status) .. '; message=' ..
                tostring(action_result.message or ''))
        print(string.format('[%s] %s UID=%s -> %s%s [%s]', cfg.id, msg.mailbox, tostring(msg.uid), decision,
            rule_id and (' (' .. rule_id .. ')') or '', tostring(action_result.status)))
        return action_result
    end

    local function process(uid)
        local known = cache[uid]
        local same_rules = known and known.rules_version == opts.rules_version

        if same_rules and is_done(known.action_status, apply, llm_apply) then
            stats.cached = stats.cached + 1
            return
        end

        -- Décision déjà prise mais action non terminée (échec, plafond, ou dry-run précédent) : on rejoue l'action sans relire le message.
        if same_rules and known.action then
            local r = run_action({
                mailbox = conn.mailbox,
                uid = uid
            }, known.decision, known.action, known.rule_id)
            store:update_action_status(cfg.id, conn.mailbox, conn.uidvalidity, uid, r.status, r.message)
            if r.status == 'pending' then
                stats.deferred = stats.deferred + 1
            else
                stats.retried = stats.retried + 1
            end
            return
        end

        if opts.max_fetch and fetched >= opts.max_fetch then
            stats.deferred = stats.deferred + 1
            return
        end
        fetched = fetched + 1

        local msg = adapter.fetch(conn, uid, req)
        local result
        if store:is_undone(cfg.id, msg.features.message_id) then
            result = {
                decision = 'none',
                action = {
                    type = 'none'
                },
                source = 'undo',
                advisories = {}
            }
        else
            result = rules.evaluate(opts.compiled, msg.features, cfg.id)
            if result.decision == 'none' and llm then
                local verdict = classify_with_llm(msg, uid)
                if not verdict then
                    -- Aucune décision enregistrée : le message sera relu et reclassé au prochain cycle.
                    stats.llm_deferred = stats.llm_deferred + 1
                    return
                end
                result = llm_result(verdict)
            end
        end
        local record = {
            account_id = cfg.id,
            mailbox = msg.mailbox,
            uidvalidity = msg.uidvalidity,
            uid = msg.uid,
            message_id = msg.features.message_id,
            source = result.source,
            decision = result.decision,
            rule_id = result.rule_id,
            confidence = result.confidence,
            reason = result.reason,
            advisories = #(result.advisories or {}) > 0 and table.concat(result.advisories, ',') or nil,
            rules_version = opts.rules_version
        }
        if opts.store_headers ~= false then
            local f = msg.features
            record.from_addr = U.truncate_utf8(f.from, 200)
            record.to_addr = U.truncate_utf8(f.to, 200)
            record.subject = U.truncate_utf8(f.subject, 200)
            record.msg_date = U.truncate_utf8(f.date, 64)
        end

        store:log(cfg.id, msg.mailbox, msg.uid, 'INFO', 'decision',
            'decision=' .. result.decision .. '; source=' .. tostring(result.source) .. '; rule=' ..
                tostring(result.rule_id or '-') .. '; advisories=' .. table.concat(result.advisories or {}, ',') ..
                (result.reason and ('; reason=' .. result.reason) or ''))

        if result.decision == 'none' then
            stats.unmatched = stats.unmatched + 1
            record.action_status = 'not_required'
        elseif result.source == 'llm' and not llm_apply then
            stats.matched = stats.matched + 1
            record.action = result.action
            record.action_status = 'suggested'
            record.action_message = result.reason
            print(string.format('[%s] %s UID=%s -> %s (%s) [suggested]', cfg.id, msg.mailbox, tostring(msg.uid),
                result.decision, result.rule_id))
        else
            stats.matched = stats.matched + 1
            record.action = result.action
            local r = run_action(msg, result.decision, result.action, result.rule_id)
            record.action_status = r.status
            record.action_message = r.message
            if r.status == 'pending' then
                stats.deferred = stats.deferred + 1
            end
        end

        -- Sauvegarde après l'action : un message n'est « terminé » que si son statut le dit.
        store:save_decision(record)
    end

    for _, uid in ipairs(adapter.list(conn)) do
        stats.seen = stats.seen + 1
        local ok, err = pcall(process, uid)
        if not ok then
            stats.errors = stats.errors + 1
            store:log(cfg.id, conn.mailbox, uid, 'ERROR', 'message_failed', tostring(err))
            io.stderr:write('[', cfg.id, '] UID ', tostring(uid), ' ERREUR: ', tostring(err), '\n')
        end
    end
    return stats
end
return M
