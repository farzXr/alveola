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
  alerts: '/alerts',
  members: '/members',
  deliveryLog: '/delivery-log',
} as const;

/** Адрес страницы устройства. */
export function devicePath(deviceId: string): string {
  return PATHS.device.replace(':deviceId', encodeURIComponent(deviceId));
}

/** Состояние перехода на страницу входа: куда вернуться после входа. */
export interface LoginState {
  from: string;
}
