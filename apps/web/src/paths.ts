// Адреса экранов. Ссылки и переходы используют эти константы, а не
// строковые литералы, чтобы переименование маршрута не оставляло битых
// ссылок.
export const PATHS = {
  login: '/login',
  dashboard: '/',
  devices: '/devices',
  rules: '/rules',
  alerts: '/alerts',
  members: '/members',
  deliveryLog: '/delivery-log',
} as const;

/** Состояние перехода на страницу входа: куда вернуться после входа. */
export interface LoginState {
  from: string;
}
