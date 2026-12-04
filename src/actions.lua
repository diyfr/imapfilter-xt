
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

-- Recherche un dossier dans la liste des boîtes disponibles.
local function folder_exists(account, folder_name)
    local folders, err = checked('Liste des dossiers', function()
        return account:list_all()
    end)

    if not folders then
        return nil, err
    end

    for _, folder in pairs(folders) do
        if type(folder) == 'table' then
            local name = folder.name or folder.mailbox or folder[1]

            if name == folder_name then
                return true
            end
        elseif folder == folder_name then
            return true
        end
    end

    return false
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
        return result('failed', 'Action non prise en charge : ' ..
            tostring(action.type))
    end

    local target = action.folder

    if type(target) ~= 'string' or target == '' then
        return result('failed', 'Dossier cible manquant')
    end

    if opts.apply ~= true then
        return result(
            'simulated',
            'Déplacement simulé vers ' .. target
        )
    end

    local exists, err = folder_exists(conn.account, target)

    if exists == nil then
        return result('failed', err)
    end

    if not exists then
        return result(
            'failed',
            'Dossier cible inexistant : ' .. target
        )
    end

    -- Vérifier la disponibilité de MOVE.
    -- Le support réel dépend de la version d'IMAPFilter.
    local mailbox = conn.account[msg.mailbox]

    if not mailbox then
        return result('failed', "Impossible d'accéder à la boîte source")
    end

    local message = mailbox[msg.uid]

    if not message then
        return result('failed', 'Message introuvable : UID ' ..
            tostring(msg.uid))
    end

    -- Déplacement via l'API IMAPFilter.
    -- On refuse toute opération destructive non vérifiée.
    if type(message.move_messages) == 'function' then
        local ok, move_err = checked('Déplacement IMAP', function()
            return message:move_messages(conn.account[target])
        end)

        if not ok then
            return result('failed', move_err or 'Échec du déplacement')
        end

        return result('applied', 'Message déplacé vers ' .. target)
    end

    return result(
        'failed',
        'API MOVE non disponible dans cette installation IMAPFilter ; ' ..
        'aucune suppression ni purge effectuée'
    )
end

return M
