-- Отбор просроченных устройств шарда (10h/03, claimExpiredScript): отбор,
-- проверка состояния, перевод в OFFLINE и удаление из индекса — ОДНА
-- операция. Две реплики, обходящие один шард, получают переход ровно
-- одна: вторая видит устройство уже вне индекса.
-- KEYS[1] — индекс обхода шарда. ARGV[1] — сейчас (мс), ARGV[2] — предел
-- выборки, ARGV[3] — префикс ключа записи устройства.
-- Записи устройств адресуются внутри сценария: Redis — в режиме Sentinel,
-- а не Cluster (13a-technology-stack.md, раздел 11.5), все ключи в одном
-- узле.
-- Ответ: по пять значений на переход — устройство, прежнее состояние,
-- организация, площадка, последний признак (мс).
local now = tonumber(ARGV[1])
local ids = redis.call('ZRANGE', KEYS[1], '-inf', now, 'BYSCORE', 'LIMIT', 0, tonumber(ARGV[2]))
local out = {}
for _, id in ipairs(ids) do
    local key = ARGV[3] .. id
    redis.call('ZREM', KEYS[1], id)
    local h = redis.call('HMGET', key, 'status', 'deadline', 'tenant', 'site', 'last_seen')
    local deadline = tonumber(h[2]) or 0
    -- Записи нет (снята отвязкой) — устройство просто уходит из индекса:
    -- пустое хранилище не означает, что устройство молчит (coldStartRule).
    if h[3] and h[1] ~= 'OFFLINE' and deadline <= now then
        redis.call('HSET', key, 'status', 'OFFLINE', 'reason', 'HEARTBEAT_TIMEOUT', 'changed', now)
        table.insert(out, id)
        table.insert(out, h[1] or 'UNKNOWN')
        table.insert(out, h[3])
        table.insert(out, h[4] or '')
        table.insert(out, h[5] or '0')
    end
end
return out
