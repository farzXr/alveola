// Текст ошибки запроса для человека. Экраны показывают его в ErrorAlert,
// а различают случаи (если нужно) по error.is(type), а не по тексту.
import { ApiError } from '@alveola/api-client';

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    // detail — пояснение сервера (у каждого ответа Gateway он есть, для
    // 404 — одинаковый во всех неразличимых случаях, FR-51); title —
    // запасной вариант для тела без detail.
    if (error.problem) return error.problem.detail ?? error.problem.title;
    // Тело не Problem: ответ прокси или балансировщика (502, 504).
    return `Сервер недоступен (HTTP ${error.status}). Повторите попытку позже.`;
  }
  // fetch отклоняет промис с TypeError, если ответа нет вовсе: сеть,
  // DNS, разорванное соединение.
  if (error instanceof TypeError) return 'Нет связи с сервером. Проверьте подключение и повторите попытку.';
  return 'Непредвиденная ошибка. Обновите страницу.';
}
