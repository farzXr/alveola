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

// Площадки организации (R1.3.12): «Корпус А» и «Корпус Б».
export const SITE_A = '0192f0c8-0000-7000-8000-00000000005a';
export const SITE_B = '0192f0c8-0000-7000-8000-00000000005b';
export const SITES = `/organizations/${ORG_ID}/sites`;
export const siteA: Schema<'Site'> = { siteId: SITE_A, name: 'Корпус А', deviceCount: 1 };
export const siteB: Schema<'Site'> = { siteId: SITE_B, name: 'Корпус Б', deviceCount: 0 };

/** Ответ listSites с данными площадками. */
export function sitesList(...items: Schema<'Site'>[]): { items: Schema<'Site'>[]; nextCursor: null } {
  return { items, nextCursor: null };
}

/**
 * Участник без роли организации, только с ролями на площадках (FR-55):
 * сервер сужает ему перечни до его площадок, а действия решает роль на
 * площадке ресурса.
 */
export function siteMember(grants: NonNullable<Schema<'CurrentUser'>['siteGrants']>): Schema<'CurrentUser'> {
  return {
    userId: USER_ID,
    email: 'engineer@example.com',
    organizationId: ORG_ID,
    organizationName: owner.organizationName,
    emailVerified: true,
    siteGrants: grants,
  };
}

/**
 * Учётная запись входа через корпоративный SSO до принятия приглашения
 * (R1.8.3): привязана к организации провайдера, ролей нет.
 */
export const federatedNewcomer: Schema<'CurrentUser'> = {
  userId: USER_ID,
  email: 'ivan@school42.ru',
  organizationId: ORG_ID,
  organizationName: owner.organizationName,
  emailVerified: true,
};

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
