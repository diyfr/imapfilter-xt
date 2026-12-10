local yaml = require("lyaml")

local filename = arg[1] or "./docker/config/accounts.yaml"

local function fail(message)
    io.stderr:write("ERREUR: " .. message .. "\n")
    os.exit(1)
end

print("=== Test du fichier de configuration ===")
print("Fichier : " .. filename)

-- Lecture du fichier
local file, err = io.open(filename, "r")
if not file then
    fail("Impossible de lire le fichier : " .. tostring(err))
end

local content = file:read("*a")
file:close()

if not content or content == "" then
    fail("Le fichier est vide")
end

print("[OK] Lecture du fichier")

-- Analyse YAML
local ok, config = pcall(yaml.load, content)

if not ok then
    fail("Erreur YAML : " .. tostring(config))
end

if type(config) ~= "table" then
    fail("La racine YAML doit être une table")
end

print("[OK] Syntaxe YAML")

-- Version
if type(config.version) ~= "number" then
    fail("version doit être un nombre")
end

print("[OK] Version : " .. config.version)

-- Liste des comptes
if type(config.accounts) ~= "table" then
    fail("accounts doit être une liste")
end

if #config.accounts == 0 then
    fail("Aucun compte configuré")
end

print("[OK] Nombre de comptes : " .. #config.accounts)

-- Vérification des comptes
for i, account in ipairs(config.accounts) do
    print("\n--- Compte " .. i .. " ---")

    if type(account) ~= "table" then
        fail("Le compte " .. i .. " n'est pas une table")
    end

    local required = {
        "id",
        "server",
        "username",
        "mailbox",
        "secret_env"
    }

    for _, field in ipairs(required) do
        if type(account[field]) ~= "string" or account[field] == "" then
            fail("Compte " .. i .. " : champ " .. field .. " invalide")
        end
        print("[OK] " .. field .. " : " .. account[field])
    end

    if account.ssl ~= nil and type(account.ssl) ~= "boolean" then
        fail("Compte " .. i .. " : ssl doit être true ou false")
    end

    print("[OK] ssl : " .. tostring(account.ssl))

    if account.uidvalidity ~= nil then
        local uidvalidity = tonumber(account.uidvalidity)
        if not uidvalidity then
            fail("Compte " .. i .. " : uidvalidity invalide")
        end

        print("[OK] uidvalidity (repli) : " .. uidvalidity)
    else
        print("[OK] uidvalidity : détection automatique")
    end

    local secret = os.getenv(account.secret_env)
    if not secret or secret == "" then
        fail("Variable d'environnement absente : " .. account.secret_env)
    end

    print("[OK] Variable secrète présente : " .. account.secret_env)
end

print("\n=== SUCCÈS : account.yml est valide ===")