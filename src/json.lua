-- JSON minimal (encodage / décodage) sans dépendance externe.
local M = {}

M.null = setmetatable({}, {
    __tostring = function()
        return 'null'
    end
})

local ESCAPES = {
    ['"'] = '\\"',
    ['\\'] = '\\\\',
    ['\b'] = '\\b',
    ['\f'] = '\\f',
    ['\n'] = '\\n',
    ['\r'] = '\\r',
    ['\t'] = '\\t'
}

local function encode_string(s)
    return '"' .. s:gsub('[%c"\\]', function(c)
        return ESCAPES[c] or string.format('\\u%04x', c:byte())
    end) .. '"'
end

local function encode(v)
    local t = type(v)
    if t == 'string' then
        return encode_string(v)
    elseif t == 'number' then
        if v ~= v or v == math.huge or v == -math.huge then
            return 'null'
        end
        return math.type(v) == 'integer' and tostring(v) or string.format('%.14g', v)
    elseif t == 'boolean' then
        return tostring(v)
    elseif t == 'nil' or v == M.null then
        return 'null'
    elseif t == 'table' then
        if v[1] ~= nil then
            local parts = {}
            for i = 1, #v do
                parts[i] = encode(v[i])
            end
            return '[' .. table.concat(parts, ',') .. ']'
        end
        local keys = {}
        for k in pairs(v) do
            keys[#keys + 1] = tostring(k)
        end
        table.sort(keys)
        local parts = {}
        for _, k in ipairs(keys) do
            parts[#parts + 1] = encode_string(k) .. ':' .. encode(v[k])
        end
        return '{' .. table.concat(parts, ',') .. '}'
    end
    error('type non encodable en JSON : ' .. t)
end

function M.encode(v)
    return encode(v)
end

local function skip(s, i)
    return s:find('[^ \t\r\n]', i) or #s + 1
end

local function fail(i, msg)
    error('JSON invalide en position ' .. i .. ' : ' .. msg, 0)
end

local decode_value

local function decode_string(s, i)
    local out = {}
    i = i + 1
    while true do
        local j = s:find('["\\]', i)
        if not j then
            fail(i, 'chaîne non terminée')
        end
        out[#out + 1] = s:sub(i, j - 1)
        if s:sub(j, j) == '"' then
            return table.concat(out), j + 1
        end
        local e = s:sub(j + 1, j + 1)
        if e == 'u' then
            local hex = s:match('^%x%x%x%x', j + 2)
            if not hex then
                fail(j, 'séquence \\u invalide')
            end
            local cp = tonumber(hex, 16)
            i = j + 6
            if cp >= 0xD800 and cp <= 0xDBFF then
                local low = s:match('^\\u(%x%x%x%x)', i)
                local low_cp = low and tonumber(low, 16)
                if low_cp and low_cp >= 0xDC00 and low_cp <= 0xDFFF then
                    cp = 0x10000 + ((cp - 0xD800) << 10) + (low_cp - 0xDC00)
                    i = i + 6
                else
                    cp = 0xFFFD
                end
            elseif cp >= 0xDC00 and cp <= 0xDFFF then
                cp = 0xFFFD
            end
            out[#out + 1] = utf8.char(cp)
        else
            local map = {
                b = '\b',
                f = '\f',
                n = '\n',
                r = '\r',
                t = '\t',
                ['"'] = '"',
                ['\\'] = '\\',
                ['/'] = '/'
            }
            if not map[e] then
                fail(j, 'échappement inconnu')
            end
            out[#out + 1] = map[e]
            i = j + 2
        end
    end
end

function decode_value(s, i)
    i = skip(s, i)
    local c = s:sub(i, i)
    if c == '{' then
        local obj = {}
        i = skip(s, i + 1)
        if s:sub(i, i) == '}' then
            return obj, i + 1
        end
        while true do
            i = skip(s, i)
            if s:sub(i, i) ~= '"' then
                fail(i, 'clé attendue')
            end
            local key
            key, i = decode_string(s, i)
            i = skip(s, i)
            if s:sub(i, i) ~= ':' then
                fail(i, '":" attendu')
            end
            obj[key], i = decode_value(s, i + 1)
            i = skip(s, i)
            local d = s:sub(i, i)
            if d == '}' then
                return obj, i + 1
            elseif d ~= ',' then
                fail(i, '"," ou "}" attendu')
            end
            i = i + 1
        end
    elseif c == '[' then
        local arr = {}
        i = skip(s, i + 1)
        if s:sub(i, i) == ']' then
            return arr, i + 1
        end
        while true do
            arr[#arr + 1], i = decode_value(s, i)
            i = skip(s, i)
            local d = s:sub(i, i)
            if d == ']' then
                return arr, i + 1
            elseif d ~= ',' then
                fail(i, '"," ou "]" attendu')
            end
            i = i + 1
        end
    elseif c == '"' then
        return decode_string(s, i)
    elseif s:sub(i, i + 3) == 'true' then
        return true, i + 4
    elseif s:sub(i, i + 4) == 'false' then
        return false, i + 5
    elseif s:sub(i, i + 3) == 'null' then
        return M.null, i + 4
    end
    local num = s:match('^-?%d+%.?%d*[eE]?[+-]?%d*', i)
    if not num or num == '' then
        fail(i, 'valeur inattendue')
    end
    return tonumber(num) or fail(i, 'nombre invalide'), i + #num
end

function M.decode(s)
    if type(s) ~= 'string' then
        error('JSON invalide : chaîne attendue', 0)
    end
    local value, i = decode_value(s, 1)
    if skip(s, i) <= #s then
        fail(i, 'contenu après la valeur')
    end
    return value
end

return M
