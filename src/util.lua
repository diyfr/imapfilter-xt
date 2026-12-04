local M = {}
function M.trim(s)
    return (tostring(s or ''):gsub('^%s+', ''):gsub('%s+$', ''))
end
function M.lower(s)
    return M.trim(s):lower()
end
function M.contains(haystack, needle)
    return M.lower(haystack):find(M.lower(needle), 1, true) ~= nil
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
return M
