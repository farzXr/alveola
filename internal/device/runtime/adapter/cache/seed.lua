-- Засев одного привязанного устройства (10h/03, seedRule).
-- KEYS[1] — запись устройства, KEYS[2] — индекс шарда.
-- ARGV[1] — устройство, ARGV[2] — организация, ARGV[3] — площадка,
-- ARGV[4] — срок (мс): сейчас плюс порог, льготный период.
-- Запись есть — уточняются организация и площадка, состояние и срок не
-- меняются (засев не перекрывает признаки живости). Записи нет —
-- UNKNOWN со сроком в индексе: молчащее устройство обход переведёт в
-- OFFLINE по истечении льготного периода.
if redis.call('EXISTS', KEYS[1]) == 1 then
    redis.call('HSET', KEYS[1], 'tenant', ARGV[2], 'site', ARGV[3])
    return 0
end
redis.call('HSET', KEYS[1], 'tenant', ARGV[2], 'site', ARGV[3], 'status', 'UNKNOWN', 'reason', 'UNKNOWN',
    'last_seen', 0, 'changed', 0, 'deadline', ARGV[4])
redis.call('ZADD', KEYS[2], tonumber(ARGV[4]), ARGV[1])
return 1
