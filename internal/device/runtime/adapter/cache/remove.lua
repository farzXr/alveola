-- Снятие устройства с наблюдения (отвязка): запись и место в индексе
-- удаляются, прежняя запись возвращается.
-- KEYS[1] — запись устройства, KEYS[2] — индекс шарда; ARGV[1] — устройство.
local h = redis.call('HMGET', KEYS[1], 'tenant', 'site', 'status', 'reason', 'last_seen', 'changed')
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
if not h[1] then
    return {}
end
return h
