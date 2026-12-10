local M = {}
local Mime = require('mime')

local function parse_headers(raw)
    local headers = {}
    local current

    for line in (raw or ''):gmatch('[^\r\n]+') do
        if line:match('^[ \t]') and current then
            headers[current] = headers[current] .. ' ' .. line:gsub('^[ \t]+', '')
        else
            local key, value = line:match('^([^:]+):%s*(.*)$')
            if key then
                current = key:lower()
                headers[current] = value
            end
        end
    end

    return headers
end

local function checked(label, fn)
    local ok, result = pcall(fn)
    if not ok then
        error(label .. ' : ' .. tostring(result), 0)
    end
    return result
end

local function shell_quote(s)
    return "'" .. tostring(s):gsub("'", "'\\''") .. "'"
end

-- Extrait l'UIDVALIDITY d'une réponse "* STATUS <boîte> (UIDVALIDITY n)".
function M.parse_uidvalidity(output)
    for line in (output or ''):gmatch('[^\r\n]+') do
        local value = line:match('^%* STATUS .-%(.-UIDVALIDITY (%d+)')
        if value then
            return value
        end
    end
    return nil
end

-- IMAPFilter n'expose pas UIDVALIDITY : on interroge le serveur avec openssl.
function M.detect_uidvalidity(cfg)
    local root = os.getenv('MAILFILTER_ROOT') or '.'
    local ssl = cfg.ssl ~= false
    local env = {
        MF_HOST = cfg.server,
        MF_PORT = tostring(cfg.port or (ssl and 993 or 143)),
        MF_USER = cfg.username,
        MF_MAILBOX = cfg.mailbox or 'INBOX',
        MF_SECRET_ENV = cfg.secret_env,
        MF_STARTTLS = ssl and '0' or '1',
        MF_VERIFY = cfg.tls_verify == false and '0' or '1'
    }

    local parts = {}
    for k, v in pairs(env) do
        parts[#parts + 1] = k .. '=' .. shell_quote(v)
    end

    local pipe = io.popen(table.concat(parts, ' ') .. ' sh ' .. shell_quote(root .. '/bin/imap_status.sh') ..
        ' 2>/dev/null')
    if not pipe then
        return nil
    end
    local output = pipe:read('a')
    pipe:close()
    return M.parse_uidvalidity(output)
end

function M.connect(cfg)
    assert(type(cfg) == 'table', 'Configuration du compte invalide')
    assert(type(cfg.id) == 'string', 'Identifiant du compte manquant')
    assert(type(cfg.server) == 'string', 'Serveur IMAP manquant')
    assert(type(cfg.username) == 'string', 'Utilisateur IMAP manquant')

    local secret_env = assert(cfg.secret_env, 'secret_env manquant')
    local password = os.getenv(secret_env)

    assert(password and password ~= '', 'Secret absent de la variable ' .. secret_env)

    local detected = M.detect_uidvalidity(cfg)
    local configured = cfg.uidvalidity ~= nil and tostring(cfg.uidvalidity) or nil
    local uidvalidity = detected or configured

    assert(uidvalidity, 'UIDVALIDITY introuvable pour ' .. cfg.id ..
        ' (détection impossible et valeur absente de accounts.yaml)')
    if detected and configured and detected ~= configured then
        io.stderr:write('[', cfg.id, '] UIDVALIDITY configuré (', configured, ') différent du serveur (', detected,
            ') : valeur du serveur utilisée\n')
    end

    local options = {
        server = cfg.server,
        username = cfg.username,
        password = password
    }

    if cfg.port then
        options.port = cfg.port
    end

    if cfg.ssl ~= false then
        options.ssl = 'auto'
    end

    local account = checked('Connexion IMAP pour ' .. cfg.id, function()
        return IMAP(options)
    end)

    return {
        account = account,
        cfg = cfg,
        mailbox = cfg.mailbox or 'INBOX',
        uidvalidity = tostring(uidvalidity)
    }
end

-- Liste uniquement les UID de la boîte (aucun téléchargement de message).
function M.list(conn)
    assert(type(conn) == 'table', 'Connexion invalide')

    local box = checked('Accès à ' .. conn.mailbox, function()
        return conn.account[conn.mailbox]
    end)

    local selected = checked('Sélection des messages', function()
        return box:select_all()
    end)

    local uids = {}
    for _, item in ipairs(selected) do
        uids[#uids + 1] = item[2]
    end
    -- Les messages les plus récents d'abord : ils sont filtrés en priorité si le nombre de messages lus par cycle est plafonné.
    table.sort(uids, function(a, b)
        return a > b
    end)
    return uids
end

local MAX_PART_SIZE = 1000000

local function address(value)
    return ((value:match('<([^<>]*)>') or value):gsub('%s', '')):lower()
end

local function read_text(message, uid, structure, info)
    if info.text_part then
        local raw = checked('Lecture du texte UID ' .. tostring(uid), function()
            return message:fetch_part(info.text_part)
        end) or ''
        return Mime.decode_part(raw, info.text_encoding, info.text_type)
    elseif next(structure) == nil then
        return Mime.to_utf8(checked('Lecture du corps UID ' .. tostring(uid), function()
            return message:fetch_body()
        end) or '')
    end
    return ''
end

-- Texte du message (sans pièces jointes) chargé à la demande, par exemple pour la classification par un LLM.
function M.fetch_text(conn, uid)
    local message = checked('Accès au message UID ' .. tostring(uid), function()
        return conn.account[conn.mailbox][uid]
    end)
    local structure = checked('Lecture de la structure UID ' .. tostring(uid), function()
        return message:fetch_structure()
    end) or {}
    local info = Mime.analyze_structure(structure, MAX_PART_SIZE)
    return read_text(message, uid, structure, info), info.has_attachment
end

-- Charge un message ; la structure MIME et le texte ne sont lus que si les règles en ont besoin.
-- Seule la partie texte utile est téléchargée (jamais les pièces jointes).
function M.fetch(conn, uid, req)
    req = req or {}

    local message = checked('Accès au message UID ' .. tostring(uid), function()
        return conn.account[conn.mailbox][uid]
    end)

    local raw_header = checked('Lecture des en-têtes UID ' .. tostring(uid), function()
        return message:fetch_header()
    end) or ''

    local headers = parse_headers(raw_header)
    for key, value in pairs(headers) do
        headers[key] = Mime.decode_words(value)
    end

    local body = ''
    local attachment = false
    if req.body or req.structure then
        local structure = checked('Lecture de la structure UID ' .. tostring(uid), function()
            return message:fetch_structure()
        end) or {}
        local info = Mime.analyze_structure(structure, MAX_PART_SIZE)
        attachment = info.has_attachment

        if req.body then
            body = read_text(message, uid, structure, info)
        end
    end

    local reply_to = headers['reply-to']
    local from = headers.from

    return {
        mailbox = conn.mailbox,
        uid = uid,
        uidvalidity = conn.uidvalidity,
        features = {
            from = from or '',
            to = headers.to or '',
            subject = headers.subject or '',
            date = headers.date or '',
            body = body,
            headers = headers,
            message_id = headers['message-id'] or '',
            has_attachment = attachment,
            reply_to_differs_from = reply_to ~= nil and from ~= nil and address(reply_to) ~= address(from)
        }
    }
end

return M

