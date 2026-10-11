-- Отзыв сертификата устройства без отвязки (device.certificate.revoked,
-- R1.6.2; 10h/06, reasonMatters: CERTIFICATE_REVOKED): OFFLINE с причиной
-- CERTIFICATE_REVOKED и снятие с обхода — устройство с отозванным
-- сертификатом не подключится, и обход через порог прислал бы тревогу о
-- потере связи. Запись остаётся: устройство по-прежнему привязано, и
-- признак живости после нового выпуска сертификата вернёт его в ONLINE.
-- KEYS[1] — запись устройства, KEYS[2] — индекс шарда.
-- ARGV[1] — устройство, ARGV[2] — момент отзыва (мс), ARGV[3] —
-- организация события.
-- Ответ: {0} — записи нет; {2} — запись другой организации (устройство с
-- тех пор перепривязано: тревоги прежней закрыла смена привязки);
-- {1, прежнее состояние, площадка, последний признак} — переход.
local h = redis.call('HMGET', KEYS[1], 'tenant', 'status', 'last_seen', 'site')
if not h[1] then
    return {0}
end
if h[1] ~= ARGV[3] then
    return {2}
end
redis.call('HSET', KEYS[1], 'status', 'OFFLINE', 'reason', 'CERTIFICATE_REVOKED', 'changed', ARGV[2], 'deadline', 0)
redis.call('ZREM', KEYS[2], ARGV[1])
return {1, h[2] or 'UNKNOWN', h[4] or '', tostring(tonumber(h[3]) or 0)}
