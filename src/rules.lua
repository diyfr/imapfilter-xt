local U = require('util')
local M = {}
-- La validation est dupliquée côté interface web (ui/internal/rules). Les deux implémentations sont
-- comparées par tests/rules_conformance.json : toute modification ici doit y être répercutée.
local valid_actions = {
    move = true,
    review = true,
    none = true
}
local RULE_KEYS = {
    id = true,
    comment = true,
    enabled = true,
    priority = true,
    mode = true,
    accounts = true,
    match = true,
    action = true
}
local MATCH_KEYS = {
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
-- Chaque message d'erreur commence par le chemin de l'élément fautif.
local function assert_type(ok, msg)
    if not ok then
        error('Règles YAML : ' .. msg, 3)
    end
end
local function scalar(v)
    return type(v) == 'string' or type(v) == 'number' or type(v) == 'boolean'
end
local function sorted_keys(t)
    local keys = {}
    for k in pairs(t) do
        keys[#keys + 1] = k
    end
    table.sort(keys, function(a, b)
        return tostring(a) < tostring(b)
    end)
    return keys
end
-- Une valeur de critère : texte non vide, nombre ou booléen.
local function valid_value(item)
    if type(item) == 'string' then
        return U.trim(item) ~= ''
    end
    return scalar(item)
end
local function validate_values(v, path)
    if type(v) == 'table' then
        assert_type(#v > 0, path .. ' doit contenir au moins une valeur')
        for _, item in ipairs(v) do
            assert_type(valid_value(item), path .. ' contient une valeur invalide')
        end
    else
        assert_type(valid_value(v), path .. ' doit être une valeur ou une liste')
    end
end
local function validate_match(m, path)
    assert_type(type(m) == 'table', path .. ' doit être un objet')
    assert_type(next(m) ~= nil, path .. ' doit contenir au moins un critère')
    for _, k in ipairs(sorted_keys(m)) do
        local v = m[k]
        assert_type(MATCH_KEYS[k], path .. ' : critère inconnu "' .. tostring(k) .. '"')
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
            assert_type(type(v) == 'table' and next(v) ~= nil and #v == 0,
                path .. '.headers doit être un objet non vide')
            for _, name in ipairs(sorted_keys(v)) do
                assert_type(type(name) == 'string' and U.trim(name) ~= '', path .. '.headers : nom d\'en-tête invalide')
                validate_values(v[name], path .. '.headers.' .. name)
            end
        elseif k == 'has_attachment' or k == 'reply_to_differs_from' then
            assert_type(type(v) == 'boolean', path .. '.' .. k .. ' doit être booléen')
        else
            validate_values(v, path .. '.' .. k)
        end
    end
end
function M.validate(doc)
    assert_type(type(doc) == 'table', 'document doit être un objet')
    for _, k in ipairs(sorted_keys(doc)) do
        assert_type(k == 'version' or k == 'rules', 'document : clé inconnue "' .. tostring(k) .. '"')
    end
    assert_type(doc.version == 1, 'version doit valoir 1')
    assert_type(type(doc.rules) == 'table', 'rules doit être une liste')
    local ids = {}
    for i, r in ipairs(doc.rules) do
        local p = 'rules[' .. i .. ']'
        assert_type(type(r) == 'table', p .. ' doit être un objet')
        for _, k in ipairs(sorted_keys(r)) do
            assert_type(RULE_KEYS[k], p .. ' : clé inconnue "' .. tostring(k) .. '"')
        end
        assert_type(type(r.id) == 'string' and r.id:match('^[%w_%-]+$'),
            p .. '.id obligatoire (lettres, chiffres, _ et -)')
        assert_type(not ids[r.id], p .. '.id dupliqué : ' .. r.id)
        ids[r.id] = true
        assert_type(r.comment == nil or type(r.comment) == 'string', p .. '.comment doit être du texte')
        assert_type(r.enabled == nil or type(r.enabled) == 'boolean', p .. '.enabled doit être booléen')
        assert_type(r.priority == nil or (type(r.priority) == 'number' and r.priority == r.priority),
            p .. '.priority doit être numérique')
        assert_type(r.mode == nil or r.mode == 'decisive' or r.mode == 'advisory', p .. '.mode invalide')
        if r.accounts ~= nil then
            assert_type(type(r.accounts) == 'table' and #r.accounts > 0, p .. '.accounts doit être une liste non vide')
            for j, id in ipairs(r.accounts) do
                assert_type(type(id) == 'string' and U.trim(id) ~= '', p .. '.accounts[' .. j .. '] invalide')
            end
        end
        validate_match(r.match, p .. '.match')
        assert_type(type(r.action) == 'table', p .. '.action doit être un objet')
        for _, k in ipairs(sorted_keys(r.action)) do
            assert_type(k == 'type' or k == 'folder', p .. '.action : clé inconnue "' .. tostring(k) .. '"')
        end
        assert_type(valid_actions[r.action.type], p .. '.action.type invalide (move, review ou none)')
        if r.action.type == 'move' or r.action.type == 'review' then
            assert_type(type(r.action.folder) == 'string' and U.trim(r.action.folder) ~= '',
                p .. '.action.folder obligatoire')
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
            -- Domaine de l'adresse elle-même (entre chevrons), pas celui d'un éventuel nom d'affichage.
            local domain = normalize_address(msg.from or ''):match('@([^%s>]+)') or ''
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
local function collect_requirements(m, req)
    for k, v in pairs(m) do
        if k == 'body_contains' then
            req.body = true
        elseif k == 'has_attachment' then
            req.structure = true
        elseif k == 'all' or k == 'any' then
            for _, child in ipairs(v) do
                collect_requirements(child, req)
            end
        elseif k == 'not' or k == 'except' then
            collect_requirements(v, req)
        end
    end
end

-- Empreinte du contenu fonctionnel des règles (insensible aux commentaires et à la mise en forme du YAML).
function M.fingerprint(compiled)
    local list = {}
    for _, entry in ipairs(compiled.rules) do
        -- Le commentaire n'a aucun effet sur les décisions : le modifier ne doit pas invalider le cache.
        local copy = {}
        for k, v in pairs(entry.rule) do
            if k ~= 'comment' then
                copy[k] = v
            end
        end
        list[#list + 1] = copy
    end
    return U.fingerprint(U.canonical(list))
end

-- Données à télécharger en plus des en-têtes pour évaluer les règles actives.
function M.requirements(compiled)
    local req = {
        body = false,
        structure = false
    }
    for _, entry in ipairs(compiled.rules) do
        collect_requirements(entry.rule.match, req)
    end
    return req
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
