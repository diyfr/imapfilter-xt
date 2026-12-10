local M = {}
function M.trim(s)
    return (tostring(s or ''):gsub('^%s+', ''):gsub('%s+$', ''))
end
function M.lower(s)
    return M.trim(s):lower()
end
local FOLD_GROUPS = {{'a', {'à', 'á', 'â', 'ã', 'ä', 'å', 'À', 'Á', 'Â', 'Ã', 'Ä', 'Å'}}, {'c', {'ç', 'Ç'}},
                     {'e', {'è', 'é', 'ê', 'ë', 'È', 'É', 'Ê', 'Ë'}}, {'i', {'ì', 'í', 'î', 'ï', 'Ì', 'Í', 'Î', 'Ï'}},
                     {'n', {'ñ', 'Ñ'}}, {'o', {'ò', 'ó', 'ô', 'õ', 'ö', 'Ò', 'Ó', 'Ô', 'Õ', 'Ö'}},
                     {'u', {'ù', 'ú', 'û', 'ü', 'Ù', 'Ú', 'Û', 'Ü'}}, {'y', {'ý', 'ÿ', 'Ý'}}, {'oe', {'œ', 'Œ'}},
                     {'ae', {'æ', 'Æ'}}}
local FOLD_MAP = {}
for _, group in ipairs(FOLD_GROUPS) do
    for _, ch in ipairs(group[2]) do
        FOLD_MAP[ch] = group[1]
    end
end

-- Minuscules sans accents (Latin), pour des comparaisons insensibles à la casse et aux accents.
function M.fold(s)
    s = tostring(s or '')
    if s:find('[\128-\255]') then
        s = s:gsub('[\195\197][\128-\191]', FOLD_MAP)
    end
    return s:lower()
end

function M.contains(haystack, needle)
    return M.fold(M.trim(haystack)):find(M.fold(M.trim(needle)), 1, true) ~= nil
end
function M.list(v)
    if v == nil then
        return {}
    end
    if type(v) == 'table' then
        return v
    end
    return {v}
end
function M.now()
    return os.date('!%Y-%m-%dT%H:%M:%SZ')
end
function M.safe_json_string(s)
    s = tostring(s or '')
    return '"' .. s:gsub('\\', '\\\\'):gsub('"', '\\"'):gsub('\n', '\\n'):gsub('\r', '\\r') .. '"'
end

local B64 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/'
local B64_INDEX = {}
for i = 1, #B64 do
    B64_INDEX[B64:byte(i)] = i - 1
end

function M.b64decode(s)
    local out, acc, bits = {}, 0, 0
    for i = 1, #s do
        local v = B64_INDEX[s:byte(i)]
        if v then
            acc = (acc << 6) | v
            bits = bits + 6
            if bits >= 8 then
                bits = bits - 8
                out[#out + 1] = string.char((acc >> bits) & 0xFF)
                acc = acc & ((1 << bits) - 1)
            end
        end
    end
    return table.concat(out)
end

function M.b64encode(s)
    local out = {}
    for i = 1, #s, 3 do
        local a, b, c = s:byte(i, i + 2)
        local n = (a << 16) | ((b or 0) << 8) | (c or 0)
        local chunk = {(n >> 18) & 63, (n >> 12) & 63, (n >> 6) & 63, n & 63}
        for j = 1, (c and 4) or (b and 3) or 2 do
            out[#out + 1] = B64:sub(chunk[j] + 1, chunk[j] + 1)
        end
    end
    return table.concat(out)
end

-- Nom de dossier UTF-8 -> UTF-7 modifié IMAP (RFC 3501). Une chaîne ASCII est laissée telle quelle
-- (elle peut déjà être encodée).
function M.imap_utf7(name)
    name = tostring(name)
    if not name:find('[\128-\255]') then
        return name
    end
    local out, pending = {}, {}
    local function flush()
        if #pending > 0 then
            local units = {}
            for _, cp in ipairs(pending) do
                if cp > 0xFFFF then
                    cp = cp - 0x10000
                    units[#units + 1] = string.pack('>I2', 0xD800 + (cp >> 10))
                    units[#units + 1] = string.pack('>I2', 0xDC00 + (cp & 0x3FF))
                else
                    units[#units + 1] = string.pack('>I2', cp)
                end
            end
            out[#out + 1] = '&' .. M.b64encode(table.concat(units)):gsub('/', ',') .. '-'
            pending = {}
        end
    end
    for _, cp in utf8.codes(name) do
        if cp >= 0x20 and cp <= 0x7E then
            flush()
            out[#out + 1] = cp == 0x26 and '&-' or string.char(cp)
        else
            pending[#pending + 1] = cp
        end
    end
    flush()
    return table.concat(out)
end

-- Sérialisation déterministe (clés triées) d'une valeur Lua.
function M.canonical(v)
    local t = type(v)
    if t == 'table' then
        local keys = {}
        for k in pairs(v) do
            keys[#keys + 1] = k
        end
        table.sort(keys, function(a, b)
            return tostring(a) < tostring(b)
        end)
        local parts = {}
        for _, k in ipairs(keys) do
            parts[#parts + 1] = tostring(k) .. '=' .. M.canonical(v[k])
        end
        return '{' .. table.concat(parts, ',') .. '}'
    elseif t == 'string' then
        return string.format('%q', v)
    end
    return tostring(v)
end

-- FNV-1a 64 bits : empreinte non cryptographique, suffisante pour détecter un changement de règles.
function M.fingerprint(s)
    local h = -3750763034362895579
    for i = 1, #s do
        h = (h ~ s:byte(i)) * 1099511628211
    end
    return string.format('%016x', h)
end

function M.shell_quote(s)
    return "'" .. tostring(s):gsub("'", "'\\''") .. "'"
end

-- Tronque à max caractères sans couper une séquence UTF-8 ; nil si la valeur est vide.
function M.truncate_utf8(s, max)
    s = tostring(s or '')
    if s == '' then
        return nil
    end
    if not utf8.len(s) then
        return (s:sub(1, max):gsub('[\128-\255]', '?'))
    end
    local length = utf8.len(s)
    if length <= max then
        return s
    end
    return s:sub(1, utf8.offset(s, max + 1) - 1) .. '…'
end

return M
