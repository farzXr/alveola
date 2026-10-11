// Форматирование значений для интерфейса: русская локаль, часовой пояс
// браузера. Один модуль на все экраны — иначе одно и то же показание
// выглядело бы на дашборде и на графике по-разному.

const numberFormats = new Map<number, Intl.NumberFormat>();

/**
 * Число с не более чем digits знаками после запятой: 22.399999618530273
 * → «22,4». Сервер передаёт значения показаний как float32
 * (R0.6.6, R0.6.7), и без округления в интерфейс попал бы хвост
 * двоичного представления.
 */
export function formatNumber(value: number, digits = 1): string {
  let format = numberFormats.get(digits);
  if (format === undefined) {
    format = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: digits });
    numberFormats.set(digits, format);
  }
  return format.format(value);
}

const dateTimeFormat = new Intl.DateTimeFormat('ru-RU', {
  day: '2-digit',
  month: '2-digit',
  year: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
});

const timeFormat = new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit', second: '2-digit' });

/** Дата и время: «04.10.2026, 14:03:15». Принимает строку date-time контракта или метку времени. */
export function formatDateTime(value: string | number | Date): string {
  return dateTimeFormat.format(new Date(value));
}

/** Только время: «14:03:15». */
export function formatTime(value: string | number | Date): string {
  return timeFormat.format(new Date(value));
}
