local yaml = require("lyaml")
local adapter = require("src.imapfilter_adapter")

local filename = arg[1] or "./docker/config/accounts.yaml"

local file = assert(io.open(filename, "r"))
local content = file:read("*a")
file:close()

local config = yaml.load(content)
local account = config.accounts[1]

print("=== TEST ADAPTATEUR IMAP ===")
print("Compte :", account.id)
print("Serveur :", account.server)
print("SSL :", tostring(account.ssl))
print("UIDVALIDITY :", tostring(account.uidvalidity))

print("\nConnexion à IMAP...")

local ok, result = pcall(adapter.connect, account)

if not ok then
    print("\n[ERREUR ADAPTATEUR]")
    print(result)
    os.exit(1)
end

print("[OK] adapter.connect() exécuté")
print("Objet de connexion :", type(result))
print("Compte IMAP :", type(result.account))

print("\n=== TEST TERMINÉ ===")