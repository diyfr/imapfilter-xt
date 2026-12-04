
local M = {}

local function parse_headers(raw)
    local headers = {}
    local current

    for line in (raw or ''):gmatch('[^\r\n]+') do
        if line:match('^[ \t]') and current then
            headers[current] = headers[current] .. ' ' ..
                line:gsub('^[ \t]+', '')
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

function M.connect(cfg)
    assert(type(cfg) == 'table', 'Configuration du compte invalide')
    assert(type(cfg.id) == 'string', 'Identifiant du compte manquant')
    assert(type(cfg.server) == 'string', 'Serveur IMAP manquant')
    assert(type(cfg.username) == 'string', 'Utilisateur IMAP manquant')
    assert(cfg.uidvalidity ~= nil, 'UIDVALIDITY manquant pour ' .. cfg.id)

    local secret_env = assert(cfg.secret_env, 'secret_env manquant')
    local password = os.getenv(secret_env)

    assert(password and password ~= '',
        'Secret absent de la variable ' .. secret_env)

    local options = {
        server = cfg.server,
        username = cfg.username,
        password = password
    }

    if cfg.ssl ~= false then
        options.ssl = 'auto'
    end

    local account = checked('Connexion IMAP pour ' .. cfg.id, function()
        return IMAP(options)
    end)

    return {
        account = account,
        cfg = cfg,
        uidvalidity = tostring(cfg.uidvalidity)
    }
end

function M.each_message(conn, callback)
    assert(type(conn) == 'table', 'Connexion invalide')
    assert(type(callback) == 'function', 'Callback invalide')

    local mailbox_name = conn.cfg.mailbox or 'INBOX'

    local box = checked('Accès à ' .. mailbox_name, function()
        return conn.account[mailbox_name]
    end)

    local selected = checked('Sélection des messages', function()
        return box:select_all()
    end)

    for _, item in ipairs(selected) do
        local mailbox, uid = table.unpack(item)

        local message = checked('Accès au message UID ' .. tostring(uid),
            function()
                return mailbox[uid]
            end)

        local raw_header = checked('Lecture des en-têtes UID ' .. tostring(uid),
            function()
                return message:fetch_header()
            end) or ''

        local body = checked('Lecture du corps UID ' .. tostring(uid),
            function()
                return message:fetch_body()
            end) or ''

        local structure = checked('Lecture de la structure UID ' .. tostring(uid),
            function()
                return message:fetch_structure()
            end) or {}

        local headers = parse_headers(raw_header)

        local attachment = false
        for _, part in pairs(structure) do
            if type(part) == 'table' and part.name and part.name ~= '' then
                attachment = true
                break
            end
        end

        local reply_to = headers['reply-to']
        local from = headers.from

        local features = {
            from = from or '',
            to = headers.to or '',
            subject = headers.subject or '',
            body = body,
            headers = headers,
            message_id = headers['message-id'] or '',
            has_attachment = attachment,
            reply_to_differs_from =
                reply_to ~= nil and from ~= nil
                and reply_to:lower() ~= from:lower()
        }

        callback({
            mailbox = mailbox_name,
            uid = uid,
            uidvalidity = conn.uidvalidity,
            features = features
        })
    end
end

return M
