// Текст ошибки запроса для человека. Экраны показывают его в ErrorAlert,
// а различают случаи (если нужно) по error.is(type), а не по тексту.
import { ApiError, quotaOf, type Quota } from '@alveola/api-client';

// Исчерпанный ресурс в сообщении «Достигнут предел тарифа: …»
// (схема QuotaProblem, перечисление resource).
const QUOTA_RESOURCES: Record<Quota['resource'], string> = {
  devices: 'устройств в организации',
  // Место занимает и действующее приглашение (описание resource).
  users: 'пользователей с учётом приглашений',
  sites: 'площадок',
  // Предел правил — на устройство запроса (FR-24).
  rules: 'правил на устройство',
};

/**
 * Сообщение об исчерпанном пределе тарифа по полю quota ответа 429
 * (FR-11a; US-214: «с указанием исчерпанного предела и его значения»).
 */
export function quotaMessage(quota: Quota): string {
  return `Достигнут предел тарифа: ${QUOTA_RESOURCES[quota.resource]} — ${quota.current} из ${quota.limit}. Освободите место или смените тариф.`;
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    // Исчерпанный предел тарифа называется по полю quota, а не по detail:
    // его значения — данные контракта, а текст detail может меняться.
    const quota = quotaOf(error);
    if (quota) return quotaMessage(quota);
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
