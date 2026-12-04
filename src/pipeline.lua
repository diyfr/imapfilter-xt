local M = {}
local Actions = require('actions')
function M.run_account(cfg, adapter, rules, store, opts)
    opts = opts or {};
    local conn = adapter.connect(cfg);
    local stats = {
        seen = 0,
        cached = 0,
        matched = 0,
        unmatched = 0
    }
    adapter.each_message(conn, function(msg)
        stats.seen = stats.seen + 1
        local cached = store:get_decision(cfg.id, msg.mailbox, msg.uidvalidity, msg.uid)
        if cached and cached.rules_version == opts.rules_version then
            stats.cached = stats.cached + 1;
            return
        end
        local result = rules.evaluate(opts.compiled, msg.features, cfg.id)
        if result.decision == 'none' then
            stats.unmatched = stats.unmatched + 1
        else
            stats.matched = stats.matched + 1
        end
        store:save_decision({
            account_id = cfg.id,
            mailbox = msg.mailbox,
            uidvalidity = msg.uidvalidity,
            uid = msg.uid,
            message_id = msg.features.message_id,
            source = result.source,
            decision = result.decision,
            rule_id = result.rule_id,
            rules_version = opts.rules_version
        })

        store:log(cfg.id, msg.mailbox, msg.uid, 'INFO', 'decision',
            'decision=' .. result.decision .. '; rule=' .. tostring(result.rule_id or '-') .. '; advisories=' ..
                table.concat(result.advisories or {}, ','))

        if result.decision == 'none' then
            return
        end

        local action_result = Actions.execute(conn, msg, result.action, {
            apply = opts.apply == true
        })

        store:log(cfg.id, msg.mailbox, msg.uid, action_result.status == 'applied' and 'INFO' or 'WARN', 'action',
            'decision=' .. result.decision .. '; status=' .. tostring(action_result.status) .. '; message=' ..
                tostring(action_result.message or ''))

        print(string.format('[%s] %s UID=%s -> %s%s', cfg.id, msg.mailbox, tostring(msg.uid), result.decision,
            result.rule_id and (' (' .. result.rule_id .. ')') or ''))

    end)
    return stats
end
return M
