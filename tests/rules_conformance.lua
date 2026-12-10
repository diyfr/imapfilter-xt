-- Corpus de conformité partagé avec l'interface web (ui/internal/rules) : validité et chemin de la première erreur.
package.path = './src/?.lua;' .. package.path
local Json = require('json')
local Rules = require('rules')

local f = assert(io.open('tests/rules_conformance.json', 'r'))
local corpus = Json.decode(f:read('a'))
f:close()

local failures = {}
for _, case in ipairs(corpus.cases) do
    local ok, err = pcall(Rules.validate, case.doc)
    if ok ~= case.valid then
        failures[#failures + 1] = string.format('%s : validité attendue %s, reçue %s (%s)', case.name, tostring(case.valid),
            tostring(ok), tostring(err))
    elseif not ok then
        -- le message commence (après le préfixe de position de error()) par « Règles YAML : <chemin> »
        local message = tostring(err):match('Règles YAML : (.*)$') or ''
        local expected = case.path
        local rest = message:sub(#expected + 1, #expected + 1)
        if message:sub(1, #expected) ~= expected or (rest ~= ' ' and rest ~= '') then
            failures[#failures + 1] = string.format('%s : chemin attendu "%s", message "%s"', case.name, expected, message)
        end
    end
end

if #failures > 0 then
    error(#failures .. ' cas non conformes :\n  ' .. table.concat(failures, '\n  '), 0)
end

-- Le commentaire n'invalide pas le cache ; une vraie modification, si.
local function compiled(comment, folder)
    return Rules.compile({
        version = 1,
        rules = {{
            id = 'a',
            comment = comment,
            match = {
                from = 'a@b.fr'
            },
            action = {
                type = 'move',
                folder = folder
            }
        }}
    })
end
assert(Rules.fingerprint(compiled('un', 'X')) == Rules.fingerprint(compiled('deux', 'X')), 'comment ignoré par l’empreinte')
assert(Rules.fingerprint(compiled('un', 'X')) ~= Rules.fingerprint(compiled('un', 'Y')), 'empreinte sensible à l’action')

print(string.format('OK - conformité de la validation des règles (%d cas)', #corpus.cases))
