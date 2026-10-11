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

/**
 * Длительность из секунд крупнейшей целой единицей: 86400 → «24 ч»,
 * 7776000 → «90 сут», 900 → «15 мин». Сутки — только если их не меньше
 * двух: «24 ч» привычнее, чем «1 сут».
 */
export function formatDuration(seconds: number): string {
  if (seconds >= 2 * 86_400 && seconds % 86_400 === 0) return `${seconds / 86_400} сут`;
  if (seconds % 3600 === 0) return `${seconds / 3600} ч`;
  if (seconds % 60 === 0) return `${seconds / 60} мин`;
  return `${seconds} с`;
}

/**
 * Число из поля ввода: десятичный разделитель — запятая или точка,
 * пробелы (в том числе неразрывные, которыми formatNumber разделяет
 * разряды) не учитываются. Пустая строка и не число — undefined.
 */
export function parseNumber(text: string): number | undefined {
  const normalized = text.replace(/\s/g, '').replace(',', '.');
  if (normalized === '' || !/^[-+]?(\d+\.?\d*|\.\d+)$/.test(normalized)) return undefined;
  return Number(normalized);
}

/** Значение для поля ввода: десятичная запятая, без разделителей разрядов. */
export function inputNumber(value: number): string {
  return String(value).replace('.', ',');
}
