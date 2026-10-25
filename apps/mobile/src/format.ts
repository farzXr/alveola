// Время для интерфейса приложения: русская локаль и часовой пояс
// устройства (Intl в Hermes на Android поддерживается).
const dateTime = new Intl.DateTimeFormat('ru-RU', {
  day: '2-digit',
  month: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
});

const time = new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit' });

/** «04.10, 14:03» — дата без года и время до минуты: на экране телефона год лишний. */
export function formatDateTime(value: string | number | Date): string {
  return dateTime.format(new Date(value));
}

/** «14:03». */
export function formatTime(value: string | number | Date): string {
  return time.format(new Date(value));
}
