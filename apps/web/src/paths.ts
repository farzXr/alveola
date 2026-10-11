// Адреса экранов. Ссылки и переходы используют эти константы, а не
// строковые литералы, чтобы переименование маршрута не оставляло битых
// ссылок.
export const PATHS = {
  login: '/login',
  /** Регистрация организации пользователем без организации (R0.9.2). */
  register: '/register',
  /** Восстановление доступа (R0.9.2). */
  passwordReset: '/password-reset',
  dashboard: '/',
  devices: '/devices',
  /** Привязка устройства (R0.9.5); ссылка из пустого дашборда (R0.9.3). */
  bindDevice: '/devices/bind',
  /** Страница устройства с историей показаний (R0.9.4). */
  device: '/devices/:deviceId',
  rules: '/rules',
  /** Журнал тревог (R0.9.5); ссылка из письма об оповещении (R0.8). */
  alerts: '/alerts',
  /** Карточка тревоги (R0.9.5). */
  alert: '/alerts/:alertId',
  members: '/members',
  deliveryLog: '/delivery-log',
} as const;

/** Адрес страницы устройства. */
export function devicePath(deviceId: string): string {
  return PATHS.device.replace(':deviceId', encodeURIComponent(deviceId));
}

/** Адрес карточки тревоги. */
export function alertPath(alertId: string): string {
  return PATHS.alert.replace(':alertId', encodeURIComponent(alertId));
}

/** Состояние перехода на страницу входа: куда вернуться после входа. */
export interface LoginState {
  from: string;
}
