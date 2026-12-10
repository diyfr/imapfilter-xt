local U = require('util')
local M = {}

-- cp1252 : points 0x80-0x9F différents d'ISO-8859-1
local CP1252 = {
    [0x80] = 0x20AC,
    [0x82] = 0x201A,
    [0x83] = 0x0192,
    [0x84] = 0x201E,
    [0x85] = 0x2026,
    [0x86] = 0x2020,
    [0x87] = 0x2021,
    [0x88] = 0x02C6,
    [0x89] = 0x2030,
    [0x8A] = 0x0160,
    [0x8B] = 0x2039,
    [0x8C] = 0x0152,
    [0x8E] = 0x017D,
    [0x91] = 0x2018,
    [0x92] = 0x2019,
    [0x93] = 0x201C,
    [0x94] = 0x201D,
    [0x95] = 0x2022,
    [0x96] = 0x2013,
    [0x97] = 0x2014,
    [0x98] = 0x02DC,
    [0x99] = 0x2122,
    [0x9A] = 0x0161,
    [0x9B] = 0x203A,
    [0x9C] = 0x0153,
    [0x9E] = 0x017E,
    [0x9F] = 0x0178
}
-- ISO-8859-15 : différences avec ISO-8859-1
local LATIN9 = {
    [0xA4] = 0x20AC,
    [0xA6] = 0x0160,
    [0xA8] = 0x0161,
    [0xB4] = 0x017D,
    [0xB8] = 0x017E,
    [0xBC] = 0x0152,
    [0xBD] = 0x0153,
    [0xBE] = 0x0178
}

local function single_byte_to_utf8(s, overrides)
    return (s:gsub('[\128-\255]', function(c)
        local b = c:byte()
        return utf8.char(overrides[b] or b)
    end))
end

-- Convertit un texte en UTF-8 : ISO-8859-15 / cp1252 / ISO-8859-1 selon le charset ; UTF-8 sinon.
function M.to_utf8(s, charset)
    charset = (charset or ''):lower()
    if charset == 'iso-8859-15' or charset == 'latin9' then
        return single_byte_to_utf8(s, LATIN9)
    end
    if charset == 'windows-1252' or charset == 'cp1252' or charset == 'iso-8859-1' or charset == 'latin1' then
        return single_byte_to_utf8(s, CP1252)
    end
    if utf8.len(s) then
        return s
    end
    -- charset inconnu et octets non UTF-8 : repli sur cp1252
    return single_byte_to_utf8(s, CP1252)
end

function M.decode_quoted_printable(s, header_mode)
    if header_mode then
        s = s:gsub('_', ' ')
    else
        s = s:gsub('=\r?\n', '')
    end
    return (s:gsub('=(%x%x)', function(h)
        return string.char(tonumber(h, 16))
    end))
end

-- Décode les « encoded-words » RFC 2047 d'un en-tête (=?charset?B|Q?texte?=).
function M.decode_words(value)
    value = tostring(value or '')
    if not value:find('=?', 1, true) then
        return value
    end
    -- les espaces entre deux mots encodés adjacents sont ignorés
    value = value:gsub('(%?=)[ \t]+(=%?)', '%1%2')
    return (value:gsub('=%?([^?]+)%?([BbQq])%?([^?]*)%?=', function(charset, enc, text)
        local raw
        if enc:upper() == 'B' then
            raw = U.b64decode(text)
        else
            raw = M.decode_quoted_printable(text, true)
        end
        charset = charset:gsub('%*.*$', '')
        return M.to_utf8(raw, charset)
    end))
end

local ENTITIES = {
    amp = '&',
    lt = '<',
    gt = '>',
    quot = '"',
    apos = "'",
    nbsp = ' ',
    eacute = 'é',
    egrave = 'è',
    agrave = 'à',
    ecirc = 'ê',
    ccedil = 'ç',
    euro = '€'
}

function M.html_to_text(html)
    html = html:gsub('<[Ss][Tt][Yy][Ll][Ee].-</[Ss][Tt][Yy][Ll][Ee]>', ' ')
    html = html:gsub('<[Ss][Cc][Rr][Ii][Pp][Tt].-</[Ss][Cc][Rr][Ii][Pp][Tt]>', ' ')
    html = html:gsub('<[^>]*>', ' ')
    html = html:gsub('&#(%d+);', function(n)
        local cp = tonumber(n)
        return cp and cp < 0x110000 and utf8.char(cp) or ' '
    end)
    html = html:gsub('&#[xX](%x+);', function(n)
        local cp = tonumber(n, 16)
        return cp and cp < 0x110000 and utf8.char(cp) or ' '
    end)
    html = html:gsub('&(%a+);', function(name)
        return ENTITIES[name:lower()]
    end)
    return U.trim(html:gsub('%s+', ' '))
end

-- Décode le contenu d'une partie (encodage de transfert, charset, HTML -> texte).
function M.decode_part(raw, encoding, content_type, charset)
    encoding = (encoding or ''):lower()
    local data = raw or ''
    if encoding == 'base64' then
        data = U.b64decode(data)
    elseif encoding == 'quoted-printable' then
        data = M.decode_quoted_printable(data)
    end
    data = M.to_utf8(data, charset)
    if (content_type or ''):lower() == 'text/html' then
        data = M.html_to_text(data)
    end
    return data
end

local IGNORED_ATTACHMENTS = {
    ['application/pgp-signature'] = true,
    ['application/pkcs7-signature'] = true,
    ['application/x-pkcs7-signature'] = true,
    ['application/pgp-keys'] = true
}

local function part_order(a, b)
    local pa, pb = {}, {}
    for n in a:gmatch('%d+') do
        pa[#pa + 1] = tonumber(n)
    end
    for n in b:gmatch('%d+') do
        pb[#pb + 1] = tonumber(n)
    end
    for i = 1, math.max(#pa, #pb) do
        if (pa[i] or 0) ~= (pb[i] or 0) then
            return (pa[i] or 0) < (pb[i] or 0)
        end
    end
    return false
end

-- Choisit la meilleure partie texte (text/plain de préférence, sinon text/html) d'une structure imapfilter
-- ({['1'] = {type=, name=, encoding=, size=}, ['1.1'] = ...}) et détecte les pièces jointes.
function M.analyze_structure(structure, max_size)
    local keys = {}
    for key in pairs(structure or {}) do
        keys[#keys + 1] = key
    end
    table.sort(keys, part_order)

    local plain, html, attachment
    for _, key in ipairs(keys) do
        local part = structure[key]
        if type(part) == 'table' and part.type then
            local ctype = part.type:lower()
            local named = part.name and part.name ~= ''
            if named or (ctype:sub(1, 12) == 'application/' and not IGNORED_ATTACHMENTS[ctype]) then
                attachment = true
            end
            local small_enough = not part.size or not max_size or part.size <= max_size
            if not named and small_enough then
                if ctype == 'text/plain' and not plain then
                    plain = key
                elseif ctype == 'text/html' and not html then
                    html = key
                end
            end
        end
    end

    local key = plain or html
    local part = key and structure[key]
    return {
        has_attachment = attachment == true,
        text_part = key,
        text_type = part and part.type:lower() or nil,
        text_encoding = part and part.encoding or nil
    }
end

return M
