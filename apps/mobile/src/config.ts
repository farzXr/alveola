// Параметры сборки (app.config.ts, раздел extra): адрес API, издатель и
// клиент Keycloak. Читаются при сборке служб приложения (createServices);
// отсутствие значения — дефект сборки, и приложение падает при запуске,
// а не при первом запросе.
import Constants from 'expo-constants';

export interface AppConfig {
  /** Клиентский API, например https://api.alveola.ru/api/v1. */
  apiBaseUrl: string;
  /** Издатель области клиентов Keycloak. */
  oidcIssuer: string;
  /** Публичный клиент OAuth приложения. */
  oidcClientId: string;
}

/** Параметры из extra манифеста; extra — объект из app.config.ts. */
export function readConfig(extra: Record<string, unknown> | undefined): AppConfig {
  const pick = (key: keyof AppConfig): string => {
    const value = extra?.[key];
    if (typeof value !== 'string' || value === '') {
      throw new Error(`app.config.ts: не задано extra.${key}`);
    }
    return value.replace(/\/+$/, '');
  };
  return { apiBaseUrl: pick('apiBaseUrl'), oidcIssuer: pick('oidcIssuer'), oidcClientId: pick('oidcClientId') };
}

/** Параметры текущей сборки. */
export function loadConfig(): AppConfig {
  return readConfig(Constants.expoConfig?.extra);
}
