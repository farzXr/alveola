// Данные, общие для тестов экранов.
import type { Schema } from '@alveola/api-client';

export const ORG_ID = '0192f0c8-0000-7000-8000-000000000001';
export const USER_ID = '0192f0c8-0000-7000-8000-000000000010';

/** Владелец организации с подтверждённым адресом. */
export const owner: Schema<'CurrentUser'> = {
  userId: USER_ID,
  email: 'owner@example.com',
  organizationId: ORG_ID,
  organizationName: 'ООО «Свежий воздух»',
  orgRole: 'owner',
  emailVerified: true,
};

/** Участник организации с данной ролью (права экранов R0.9.5 — по orgRole). */
export function member(orgRole: Schema<'Role'>): Schema<'CurrentUser'> {
  return { ...owner, email: `${orgRole}@example.com`, orgRole };
}

/** Учётная запись без организации: создана на странице Keycloak, организация не зарегистрирована. */
export const newcomer: Schema<'CurrentUser'> = {
  userId: USER_ID,
  email: 'owner@example.com',
  emailVerified: false,
};

/** Значение куки CSRF, которое клиент API повторяет в X-CSRF-Token. */
export const CSRF_TOKEN = 'csrf-token-1';

// jsdom принимает куку с префиксом __Host- только с Secure и Path=/
// (localhost для него — безопасный источник), как и браузер.
export function setCsrfCookie(): void {
  document.cookie = `__Host-csrf=${CSRF_TOKEN}; Secure; Path=/`;
}

export function clearCsrfCookie(): void {
  document.cookie = '__Host-csrf=; Secure; Path=/; Max-Age=0';
}
