package.path = './src/?.lua;' .. package.path
local Rules = require('rules')
local function eq(a, b, msg)
    assert(a == b, (msg or 'égalité') .. ': attendu ' .. tostring(b) .. ', reçu ' .. tostring(a))
end
local doc = {
    version = 1,
    rules = {{
        id = 'first',
        priority = 100,
        match = {
            from = {'billing@example.org'},
            subject_contains = {'invoice'}
        },
        action = {
            type = 'move',
            folder = 'Invoices'
        }
    }, {
        id = 'review',
        priority = 90,
        match = {
            all = {{
                reply_to_differs_from = true
            }, {
                subject_contains = {'urgent', 'payment'}
            }}
        },
        action = {
            type = 'review',
            folder = 'Review'
        }

    }, {
        id = 'advice',
        priority = 80,
        mode = 'advisory',
        match = {
            subject_contains = {'promo'}
        },
        action = {
            type = 'none'
        }

    }, {
        id = 'last',
        priority = 1,
        match = {
            any = {{
                from_domain = {'bad.example'}
            }, {
                has_attachment = true
            }}
        },
        action = {
            type = 'review',
            folder = 'Review'
        }

    }}
}
local c = Rules.compile(doc)
local r = Rules.evaluate(c, {
    from = 'Billing <billing@example.org>',
    subject = 'Invoice April',
    headers = {}
}, 'padawan')
eq(r.rule_id, 'first', 'priorité et correspondance expéditeur')
r = Rules.evaluate(c, {
    from = 'x@example.org',
    subject = 'Urgent payment',
    reply_to_differs_from = true,
    headers = {}
}, 'padawan')
eq(r.decision, 'review', 'review ferme')
r = Rules.evaluate(c, {
    from = 'x@example.org',
    subject = 'promo',
    headers = {}
}, 'padawan')
eq(r.decision, 'none', 'advisory non bloquante');
eq(#r.advisories, 1, 'règle indicative journalisée')
r = Rules.evaluate(c, {
    from = 'x@bad.example',
    subject = 'Hello',
    headers = {}
}, 'padawan')
eq(r.rule_id, 'last', 'OU')
-- Le domaine est celui de l'adresse, jamais celui d'un faux domaine placé dans le nom d'affichage.
r = Rules.evaluate(c, {
    from = 'alice@bad.example <mallory@evil.test>',
    subject = 'Hello',
    headers = {}
}, 'padawan')
eq(r.decision, 'none', 'from_domain ignore le nom d\'affichage')
r = Rules.evaluate(c, {
    from = '"Alice" <alice@Bad.Example>',
    subject = 'Hello',
    headers = {}
}, 'padawan')
eq(r.rule_id, 'last', 'from_domain sur l\'adresse entre chevrons')
local ok = pcall(Rules.compile, {
    version = 2,
    rules = {}
});
eq(ok, false, 'version invalide rejetée')
ok = pcall(Rules.compile, {
    version = 1,
    rules = {{
        id = 'x',
        match = {
            bogus = true
        },
        action = {
            type = 'none'
        }
    }}
});
eq(ok, false, 'critère inconnu rejeté')
print('OK - tests du moteur de règles')
dofile('tests/mime.lua')
dofile('tests/rules_conformance.lua')
dofile('tests/llm.lua')
dofile('tests/pipeline.lua')
