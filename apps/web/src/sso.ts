// Вход через корпоративный SSO организации (FR-3, US-102; R1.8.3).
//
// Решение реализации (раздел 1 R1.8.3): провайдера выбирает ссылка
// организации, а не домен адреса. Администратор раздаёт loginUrl из
// настроек федерации — страницу входа с параметром sso=<idpAlias>; она
// показывает кнопку «Войти через SSO» (US-102) и запоминает псевдоним в
// браузере для следующих входов. Пользователь без ссылки вставляет её
// (или псевдоним) в поле после «Войти через SSO». Определения провайдера
// по домену адреса нет: оно требует анонимного поиска «домен →
// организация», которого нет в контракте и которым перечисляются клиенты
// платформы, и подтверждения владения доменом.
//
// Настройки федерации (GET/PUT /organizations/{orgId}/sso) — только
// владельцу (organization.manage_billing); тариф без федерации и
// выключенный признак corporate-sso — 403 plan-feature-unavailable.
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';

export type SsoConfig = Schema<'SsoConfig'>;
export type SsoConfigRequest = Schema<'SsoConfigRequest'>;
export type SsoStatus = SsoConfig['status'];

/** Псевдоним провайдера организации: sso-<идентификатор организации>. */
const ALIAS = /^sso-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** Ключ localStorage с псевдонимом провайдера последнего входа через SSO. */
export const SSO_ALIAS_KEY = 'alveola.sso.alias';

/**
 * Псевдоним из того, что вставил пользователь: сама ссылка входа
 * (…/login?sso=…) либо псевдоним. Иное — undefined.
 */
export function parseSsoAlias(input: string): string | undefined {
  const value = input.trim();
  if (ALIAS.test(value)) return value;
  try {
    const alias = new URL(value).searchParams.get('sso') ?? '';
    return ALIAS.test(alias) ? alias : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Запомненный псевдоним. Хранилище браузера может быть недоступно
 * (приватный режим, запрет сайта) — тогда псевдонима просто нет.
 */
export function rememberedSsoAlias(): string | undefined {
  try {
    const alias = localStorage.getItem(SSO_ALIAS_KEY) ?? '';
    return ALIAS.test(alias) ? alias : undefined;
  } catch {
    return undefined;
  }
}

/** Запомнить псевдоним (undefined — забыть). */
export function rememberSsoAlias(alias: string | undefined): void {
  try {
    if (alias === undefined) localStorage.removeItem(SSO_ALIAS_KEY);
    else localStorage.setItem(SSO_ALIAS_KEY, alias);
  } catch {
    // Без хранилища псевдоним не запоминается: вход по ссылке работает.
  }
}

/** Причины отказа во входе через SSO — параметр error страницы входа. */
export const SSO_ERRORS: Record<string, { title: string; text: string }> = {
  sso_unavailable: {
    title: 'Вход через SSO недоступен',
    text:
      'Вход через корпоративную учётную запись для этой организации сейчас недоступен. ' +
      'Обратитесь к администратору организации или войдите учётной записью Alveola.',
  },
  sso_denied: {
    title: 'Вход через SSO не выполнен',
    text:
      'Корпоративная учётная запись не допущена: её адрес не относится к доменам организации ' +
      'либо учётная запись принадлежит другой организации. Обратитесь к администратору организации.',
  },
};

/** Подписи состояний федерации. */
export const SSO_STATUSES: Record<SsoStatus, { label: string; color: string }> = {
  notConfigured: { label: 'Не настроен', color: 'gray' },
  pendingVerification: { label: 'Ожидает первого входа', color: 'yellow' },
  active: { label: 'Работает', color: 'green' },
  error: { label: 'Ошибка регистрации', color: 'red' },
};

/** Настройки и их версия (ETag) — для If-Match изменения. */
export interface VersionedSso {
  config: SsoConfig;
  etag: string;
}

async function versioned<R extends { data?: SsoConfig; error?: unknown; response: Response }>(
  request: Promise<R>,
): Promise<VersionedSso> {
  const result = await request;
  const config = (await unwrap(Promise.resolve(result))) as SsoConfig;
  return { config, etag: result.response.headers.get('ETag') ?? '' };
}

export function ssoQueryKey(orgId: string) {
  return ['sso', orgId] as const;
}

/** Функция недоступна организации (тариф, признак) — не ошибка экрана. */
export function isFeatureUnavailable(error: unknown): boolean {
  return error instanceof ApiError && error.is('https://api.alveola.ru/problems/plan-feature-unavailable');
}

/** Настройки федерации с версией; повтор при 403 бессмыслен. */
export function useSsoConfig(orgId: string) {
  return useQuery({
    queryKey: ssoQueryKey(orgId),
    queryFn: () => versioned(api.GET('/organizations/{orgId}/sso', { params: { path: { orgId } } })),
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    retry: (count, error) => !isFeatureUnavailable(error) && count < 2,
  });
}

/** Сохранение (полная замена) с If-Match; ответ — новая версия в кэше. */
export function useSaveSso(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ etag, body }: { etag: string; body: SsoConfigRequest }) =>
      versioned(
        api.PUT('/organizations/{orgId}/sso', { params: { path: { orgId }, header: { 'If-Match': etag } }, body }),
      ),
    onSuccess: (saved) => {
      queryClient.setQueryData(ssoQueryKey(orgId), saved);
    },
  });
}

/** Домены из строки через запятую или пробел. */
export function parseDomains(value: string): string[] {
  return value
    .split(/[\s,;]+/)
    .map((d) => d.trim().toLowerCase())
    .filter((d) => d !== '');
}
