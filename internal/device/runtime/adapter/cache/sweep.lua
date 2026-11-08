-- Отбор просроченных устройств шарда (10h/03, claimExpiredScript): отбор,
-- проверка состояния, перевод в OFFLINE и удаление из индекса — ОДНА
-- операция. Две реплики, обходящие один шард, получают переход ровно
-- одна: вторая видит устройство уже вне индекса.
-- KEYS[1] — индекс обхода шарда, KEYS[2] — ограждающий номер шарда.
-- ARGV[1] — сейчас (мс), ARGV[2] — предел выборки, ARGV[3] — префикс ключа
-- записи устройства, ARGV[4] — ограждающий номер обходящего (10h/05,
-- fencingRule; 0 — обход без координатора).
-- Номер меньше запомненного — отказ STALE_FENCE: реплика, проспавшая
-- перебалансировку, узнаёт о потере шарда из ответа, а не из своего
-- таймера.
-- Записи устройств адресуются внутри сценария: Redis — в режиме Sentinel,
-- а не Cluster (13a-technology-stack.md, раздел 11.5), все ключи в одном
-- узле.
-- Ответ: по шесть значений на переход — устройство, прежнее состояние,
-- организация, площадка, последний признак (мс), причина.
local fence = tonumber(ARGV[4]) or 0
if fence > 0 then
    local seen = tonumber(redis.call('GET', KEYS[2])) or 0
    if fence < seen then
        return redis.error_reply('STALE_FENCE')
    end
    if fence > seen then
        redis.call('SET', KEYS[2], fence)
    end
end
local now = tonumber(ARGV[1])
local ids = redis.call('ZRANGE', KEYS[1], '-inf', now, 'BYSCORE', 'LIMIT', 0, tonumber(ARGV[2]))
local out = {}
for _, id in ipairs(ids) do
    local key = ARGV[3] .. id
    redis.call('ZREM', KEYS[1], id)
    local h = redis.call('HMGET', key, 'status', 'deadline', 'tenant', 'site', 'last_seen', 'reason')
    local deadline = tonumber(h[2]) or 0
    -- Записи нет (снята отвязкой) — устройство просто уходит из индекса:
    -- пустое хранилище не означает, что устройство молчит (coldStartRule).
    -- Штатно отключившееся и не вернувшееся к сроку (R1.2.5) — OFFLINE →
    -- OFFLINE с причиной NOT_RETURNED_AFTER_MAINTENANCE.
    local reason = nil
    if h[3] and deadline <= now then
        if h[1] ~= 'OFFLINE' then
            reason = 'HEARTBEAT_TIMEOUT'
        elseif h[6] == 'CLEAN_DISCONNECT' then
            reason = 'NOT_RETURNED_AFTER_MAINTENANCE'
        end
    end
    if reason then
        redis.call('HSET', key, 'status', 'OFFLINE', 'reason', reason, 'changed', now)
        table.insert(out, id)
        table.insert(out, h[1] or 'UNKNOWN')
        table.insert(out, h[3])
        table.insert(out, h[4] or '')
        table.insert(out, h[5] or '0')
        table.insert(out, reason)
    end
end
return out
