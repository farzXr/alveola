-- Членство реплик обхода и номер перебалансировки (10h/05, RedisLease).
-- KEYS[1] — участники (сортированное множество, ключ сортировки — срок
-- аренды, мс), KEYS[2] — состав, при котором выдан номер, KEYS[3] — номер.
-- ARGV[1] — сейчас (мс), ARGV[2] — узел, ARGV[3] — срок аренды (мс; 0 —
-- выход узла).
-- Истёкшие участники снимаются в той же операции, и номер растёт при любой
-- смене состава — входе, выходе, истечении аренды. Реплики, прочитавшие
-- один состав, получают один номер: он и есть ограждающий номер обхода.
-- Ответ: номер, затем участники по возрастанию имени.
local now = tonumber(ARGV[1])
if tonumber(ARGV[3]) > 0 then
    redis.call('ZADD', KEYS[1], now + tonumber(ARGV[3]), ARGV[2])
else
    redis.call('ZREM', KEYS[1], ARGV[2])
end
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
local members = redis.call('ZRANGE', KEYS[1], 0, -1)
table.sort(members)
local sig = table.concat(members, ',')
local epoch = tonumber(redis.call('GET', KEYS[3])) or 0
if redis.call('GET', KEYS[2]) ~= sig or epoch == 0 then
    epoch = redis.call('INCR', KEYS[3])
    redis.call('SET', KEYS[2], sig)
end
local out = {tostring(epoch)}
for _, m in ipairs(members) do
    table.insert(out, m)
end
return out
