-- Признак живости (internal/device/runtime/adapter/cache, R0.5.5).
-- KEYS[1] — запись устройства, KEYS[2] — индекс обхода его шарда.
-- ARGV[1] — устройство, ARGV[2] — момент приёма (мс), ARGV[3] — порог (мс).
-- Ответ: {0} — записи нет (устройство не привязано, не отслеживается);
-- {2} — состояние не изменилось; {1, прежнее состояние, организация,
-- площадка, момент} — переход в ONLINE.
local tenant = redis.call('HGET', KEYS[1], 'tenant')
if not tenant then
    return {0}
end
local at = tonumber(ARGV[2])
local last = tonumber(redis.call('HGET', KEYS[1], 'last_seen')) or 0
-- Задержанный признак не отодвигает срок назад.
if at < last then
    at = last
end
local deadline = at + tonumber(ARGV[3])
local prev = redis.call('HGET', KEYS[1], 'status')
redis.call('HSET', KEYS[1], 'status', 'ONLINE', 'last_seen', at, 'deadline', deadline)
redis.call('ZADD', KEYS[2], deadline, ARGV[1])
if prev == 'ONLINE' then
    return {2}
end
redis.call('HSET', KEYS[1], 'reason', 'RECONNECT', 'changed', at)
return {1, prev, tenant, redis.call('HGET', KEYS[1], 'site') or '', tostring(at)}
