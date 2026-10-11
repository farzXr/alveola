-- Привязка или смена площадки устройства. Та же организация —
-- уточняется площадка; другая (или записи нет) — новая запись UNKNOWN
-- вне индекса: наблюдение начнётся с первого признака живости.
-- KEYS[1] — запись устройства, KEYS[2] — индекс шарда.
-- ARGV[1] — устройство, ARGV[2] — организация, ARGV[3] — площадка.
local tenant = redis.call('HGET', KEYS[1], 'tenant')
if tenant == ARGV[2] then
    redis.call('HSET', KEYS[1], 'site', ARGV[3])
    return 0
end
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('HSET', KEYS[1], 'tenant', ARGV[2], 'site', ARGV[3], 'status', 'UNKNOWN', 'reason', 'UNKNOWN',
    'last_seen', 0, 'changed', 0, 'deadline', 0)
return 1
