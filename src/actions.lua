local U = require('util')

local M = {}

local function result(status, message)
    return {
        status = status,
        message = message
    }
end

local function checked(label, fn)
    local ok, value = pcall(fn)

    if not ok then
        return nil, tostring(label) .. ': ' .. tostring(value)
    end

    return value
end

function M.with_expunge(expunge, fn)
    local previous_expunge = options.expunge
    options.expunge = expunge ~= false

    local ok, value = pcall(fn)

    options.expunge = previous_expunge
    if not ok then
        error(value, 0)
    end
    return value
end

local function move_messages(mailbox, destination, msg, expunge)
    return M.with_expunge(expunge, function()
        return mailbox:move_messages(destination, {{mailbox, msg.uid}})
    end)
end

-- Les serveurs utilisent '/' ou '.' comme séparateur : on compare sans tenir compte de ce détail.
local function normalize(name)
    return (name:gsub('[%./]', '/'))
end

local function list_folders(conn)
    if conn.folder_list then
        return conn.folder_list
    end

    local folders, err = checked('Liste des dossiers', function()
        return conn.account:list_all('', '*')
    end)

    if type(folders) ~= 'table' then
        return nil, err or 'Liste des dossiers : échec'
    end

    conn.folder_list = folders
    return folders
end

-- Retourne le nom réel du dossier (UTF-7 IMAP), false s'il n'existe pas, ou nil + erreur.
function M.resolve_folder(conn, target, create)
    conn.folder_map = conn.folder_map or {}
    if conn.folder_map[target] then
        return conn.folder_map[target]
    end

    local wanted = U.imap_utf7(target)
    local folders, err = list_folders(conn)

    if not folders then
        return nil, err
    end

    local found
    for _, name in ipairs(folders) do
        if name == wanted then
            found = name
            break
        end
    end

    if not found then
        local normalized = normalize(wanted)
        for _, name in ipairs(folders) do
            if type(name) == 'string' and normalize(name) == normalized then
                found = name
                break
            end
        end
    end

    if not found and create then
        local created, create_err = checked('Création du dossier ' .. target, function()
            return conn.account:create_mailbox(wanted)
        end)
        if not created then
            return nil, create_err or ('Création du dossier impossible : ' .. target)
        end
        pcall(function()
            conn.account:subscribe_mailbox(wanted)
        end)
        folders[#folders + 1] = wanted
        found = wanted
    end

    if not found then
        return false
    end

    conn.folder_map[target] = found
    return found
end

function M.execute(conn, msg, action, opts)
    opts = opts or {}

    if type(action) ~= 'table' then
        return result('failed', 'Action invalide')
    end

    if action.type == 'none' then
        return result('skipped', 'Aucune action demandée')
    end

    if action.type ~= 'move' and action.type ~= 'review' then
        return result('failed', 'Action non prise en charge : ' .. tostring(action.type))
    end

    local target = action.folder

    if type(target) ~= 'string' or target == '' then
        return result('failed', 'Dossier cible manquant')
    end

    if opts.apply ~= true then
        return result('simulated', 'Déplacement simulé vers ' .. target)
    end

    local folder, err = M.resolve_folder(conn, target, opts.create_folders == true)

    if folder == nil then
        return result('failed', err)
    end

    if not folder then
        return result('failed', 'Dossier cible inexistant : ' .. target)
    end

    local mailbox = conn.account[msg.mailbox]

    local destination = conn.account[folder]

    if not mailbox or not destination then
        return result('failed', "Impossible d'accéder à la boîte source ou cible")
    end

    -- IMAPFilter peut purger les messages marqués \Deleted pendant le déplacement ; le réglage est global,
    -- on le limite donc à cet appel puis on restaure sa valeur précédente.
    local ok, move_err = checked('Déplacement IMAP', function()
        return move_messages(mailbox, destination, msg, opts.expunge ~= false)
    end)

    if not ok then
        return result('failed', move_err or 'Échec du déplacement')
    end

    return result('applied', 'Message déplacé vers ' .. folder)
end

return M
