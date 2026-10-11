-- Штатное отключение устройства (вебхук присутствия брокера, R1.2.5;
-- 10h/01, cleanVsAbnormal; 10h/04, cleanDisconnectRule): OFFLINE с
-- причиной CLEAN_DISCONNECT без тревоги — и срок возврата в индексе
-- обхода: не вернувшееся к сроку устройство обход переведёт в
-- NOT_RETURNED_AFTER_MAINTENANCE.
-- KEYS[1] — запись устройства, KEYS[2] — индекс шарда.
-- ARGV[1] — устройство, ARGV[2] — момент отключения (мс), ARGV[3] — срок
-- возврата (мс).
-- Ответ: {0} — записи нет (не привязано); {2} — не меняется (устройство
-- уже не на связи либо подключение или признак живости моложе события:
-- событие пришло с опозданием); {1, прежнее состояние, организация,
-- площадка, последний признак} — переход.
local h = redis.call('HMGET', KEYS[1], 'tenant', 'status', 'last_seen', 'site')
if not h[1] then
    return {0}
end
local at = tonumber(ARGV[2])
local last = tonumber(h[3]) or 0
if h[2] == 'OFFLINE' or last > at then
    return {2}
end
redis.call('HSET', KEYS[1], 'status', 'OFFLINE', 'reason', 'CLEAN_DISCONNECT', 'changed', at, 'deadline', ARGV[3])
redis.call('ZADD', KEYS[2], tonumber(ARGV[3]), ARGV[1])
return {1, h[2] or 'UNKNOWN', h[1], h[4] or '', tostring(last)}
