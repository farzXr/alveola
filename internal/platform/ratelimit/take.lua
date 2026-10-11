-- Счёт попытки по нескольким ключам (internal/platform/ratelimit, R0.5.3).
--
-- KEYS[i] — хеш счётчика: count (попыток в окне), reset (конец окна, мс),
-- locked (конец блокировки, мс; 0 — нет).
-- ARGV[1] — текущий момент, мс; далее на каждый ключ три значения:
-- предел, окно (мс), блокировка (мс; 0 — без блокировки).
--
-- Ответ: {разрешено (1|0), номер решающего ключа, остаток, сброс (мс)}.
-- Решающий ключ отклонённой попытки — заблокированный либо исчерпанный с
-- самым поздним сбросом; разрешённой — с наименьшим остатком.
--
-- Решение и запись — в одном сценарии: между чтением и записью нет окна,
-- в котором параллельная попытка увидела бы прежнее значение (10f/07:
-- «прочитать, увеличить, записать» при параллелизме N отстаёт на N).

local now = tonumber(ARGV[1])
local state = {}
local deny_i, deny_until = 0, 0

for i = 1, #KEYS do
    local a = 2 + (i - 1) * 3
    local max, window, lockout = tonumber(ARGV[a]), tonumber(ARGV[a + 1]), tonumber(ARGV[a + 2])
    local h = redis.call('HMGET', KEYS[i], 'count', 'reset', 'locked')
    local count, reset, locked = tonumber(h[1]) or 0, tonumber(h[2]) or 0, tonumber(h[3]) or 0
    if locked > now then
        -- Блокировка по времени (FR-14a): до её конца — отказ.
        if locked > deny_until then deny_i, deny_until = i, locked end
    else
        if reset <= now then
            -- Окно (или блокировка) истекло: счёт заново.
            count, reset = 0, now + window
        end
        if count >= max and reset > deny_until then
            -- Предел окна исчерпан, блокировки нет: отказ до конца окна.
            deny_i, deny_until = i, reset
        end
    end
    state[i] = {max, lockout, count, reset}
end

if deny_i > 0 then
    -- Отклонённая попытка не учитывается ни в одном ключе.
    return {0, deny_i, 0, deny_until}
end

local min_i, min_rem, min_reset = 0, -1, 0
for i = 1, #KEYS do
    local max, lockout, count, reset = state[i][1], state[i][2], state[i][3] + 1, state[i][4]
    local locked = 0
    if count >= max and lockout > 0 then
        -- Попытка, которой счётчик достиг предела, разрешена; со
        -- следующей — блокировка на lockout, после неё — новое окно.
        locked = now + lockout
        reset = locked
    end
    redis.call('HSET', KEYS[i], 'count', count, 'reset', reset, 'locked', locked)
    -- Срок жизни ключа — только уборка: решение принимается по моментам
    -- в хеше. Запас в минуту — на расхождение часов приложения и Redis.
    redis.call('PEXPIRE', KEYS[i], math.max(reset - now, 0) + 60000)
    local rem = max - count
    if min_rem < 0 or rem < min_rem then min_i, min_rem, min_reset = i, rem, reset end
end
return {1, min_i, min_rem, min_reset}
