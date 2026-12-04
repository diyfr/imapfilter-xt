local U = require('util')
local M = {}
local valid_actions = {
    move = true,
    review = true,
    none = true
}
local function assert_type(ok, msg)
    if not ok then
        error('Règles YAML : ' .. msg, 3)
    end
end
local function scalar(v)
    return type(v) == 'string' or type(v) == 'number' or type(v) == 'boolean'
end
local function validate_match(m, path)
    assert_type(type(m) == 'table', path .. ' doit être un objet')
    local allowed = {
        from = true,
        from_domain = true,
        to = true,
        subject_contains = true,
        body_contains = true,
        headers = true,
        has_attachment = true,
        reply_to_differs_from = true,
        all = true,
        any = true,
        ['not'] = true,
        except = true
    }
    for k, v in pairs(m) do
        assert_type(allowed[k], path .. ' : critère inconnu "' .. tostring(k) .. '"')
        if k == 'all' or k == 'any' then
            assert_type(type(v) == 'table' and #v > 0, path .. '.' .. k .. ' doit être une liste non vide')
            for i, child in ipairs(v) do
                validate_match(child, path .. '.' .. k .. '[' .. i .. ']')
            end
        elseif k == 'not' then
            validate_match(v, path .. '.not')
        elseif k == 'except' then
            validate_match(v, path .. '.except')
        elseif k == 'headers' then
            assert_type(type(v) == 'table', path .. '.headers doit être un objet')
        elseif k == 'has_attachment' or k == 'reply_to_differs_from' then
            assert_type(type(v) == 'boolean', path .. '.' .. k .. ' doit être booléen')
        else
            assert_type(type(v) == 'table' or scalar(v), path .. '.' .. k .. ' doit être une valeur ou une liste')
            for _, item in ipairs(U.list(v)) do
                assert_type(scalar(item), path .. '.' .. k .. ' contient une valeur invalide')
            end
        end
    end
end
function M.validate(doc)
    assert_type(type(doc) == 'table', 'document invalide')
    assert_type(doc.version == 1, 'version attendue : 1')
    assert_type(type(doc.rules) == 'table', 'rules doit être une liste')
    local ids = {}
    for i, r in ipairs(doc.rules) do
        local p = 'rules[' .. i .. ']'
        assert_type(type(r) == 'table', p .. ' doit être un objet')
        assert_type(type(r.id) == 'string' and r.id ~= '', p .. '.id obligatoire')
        assert_type(not ids[r.id], 'identifiant dupliqué : ' .. r.id);
        ids[r.id] = true
        assert_type(r.enabled == nil or type(r.enabled) == 'boolean', p .. '.enabled doit être booléen')
        assert_type(r.priority == nil or type(r.priority) == 'number', p .. '.priority doit être numérique')
        assert_type(r.mode == nil or r.mode == 'decisive' or r.mode == 'advisory', p .. '.mode invalide')
        validate_match(r.match, p .. '.match')
        assert_type(type(r.action) == 'table' and valid_actions[r.action.type], p .. '.action.type invalide')
        if r.action.type == 'move' or r.action.type == 'review' then
            assert_type(type(r.action.folder) == 'string' and r.action.folder ~= '', p .. '.action.folder obligatoire')
        end
        if r.accounts ~= nil then
            assert_type(type(r.accounts) == 'table', p .. '.accounts doit être une liste')
        end
    end
    return true
end
local function normalize_address(value)
    value = U.trim(value)
    local bracket = value:match('<([^<>]+)>')
    return U.lower(bracket or value)
end
local function eq_any(actual, expected)
    for _, v in ipairs(U.list(expected)) do
        if normalize_address(actual) == normalize_address(v) then
            return true
        end
    end
    return false
end
local function contains_any(actual, expected)
    for _, v in ipairs(U.list(expected)) do
        if U.contains(actual, v) then
            return true
        end
    end
    return false
end
local function eval(m, msg)
    for k, v in pairs(m) do
        if k == 'all' then
            for _, child in ipairs(v) do
                if not eval(child, msg) then
                    return false
                end
            end
        elseif k == 'any' then
            local yes = false;
            for _, child in ipairs(v) do
                if eval(child, msg) then
                    yes = true;
                    break
                end
            end
            if not yes then
                return false
            end
        elseif k == 'not' then
            if eval(v, msg) then
                return false
            end
        elseif k == 'except' then
            if eval(v, msg) then
                return false
            end
        elseif k == 'from' then
            if not eq_any(msg.from, v) then
                return false
            end
        elseif k == 'from_domain' then
            local domain = (msg.from or ''):match('@([^%s>]+)') or ''
            if not eq_any(domain, v) then
                return false
            end
        elseif k == 'to' then
            if not contains_any(msg.to, v) then
                return false
            end
        elseif k == 'subject_contains' then
            if not contains_any(msg.subject, v) then
                return false
            end
        elseif k == 'body_contains' then
            if not contains_any(msg.body, v) then
                return false
            end
        elseif k == 'headers' then
            for hk, hv in pairs(v) do
                if not contains_any((msg.headers or {})[hk:lower()], hv) then
                    return false
                end
            end
        elseif k == 'has_attachment' then
            if not not msg.has_attachment ~= v then
                return false
            end
        elseif k == 'reply_to_differs_from' then
            if not not msg.reply_to_differs_from ~= v then
                return false
            end
        end
    end
    return true
end
function M.compile(doc)
    M.validate(doc)
    local rules = {};
    for i, r in ipairs(doc.rules) do
        if r.enabled ~= false then
            rules[#rules + 1] = {
                rule = r,
                order = i
            }
        end
    end
    table.sort(rules, function(a, b)
        local ap, bp = a.rule.priority or 0, b.rule.priority or 0;
        if ap == bp then
            return a.order < b.order
        end
        return ap > bp
    end)
    return {
        version = doc.version,
        rules = rules
    }
end
function M.evaluate(compiled, msg, account_id)
    local advisory = {}
    for _, entry in ipairs(compiled.rules) do
        local r = entry.rule;
        local applies = true
        if r.accounts then
            applies = false;
            for _, id in ipairs(r.accounts) do
                if id == account_id then
                    applies = true
                end
            end
        end
        if applies and eval(r.match, msg) then
            if (r.mode or 'decisive') == 'advisory' then
                advisory[#advisory + 1] = r.id
            else
                return {
                    decision = r.action.type,
                    action = r.action,
                    source = 'rule',
                    rule_id = r.id,
                    advisories = advisory
                }
            end
        end
    end
    return {
        decision = 'none',
        action = {
            type = 'none'
        },
        source = 'rules',
        advisories = advisory
    }
end
return M
