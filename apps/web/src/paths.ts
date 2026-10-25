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
  /** Участники и приглашения (R0.9.6). */
  members: '/members',
  /**
   * Журнал доставки оповещений (R0.9.6); ?alertId= — оповещения одной
   * тревоги, ?siteId= — тревог одной площадки (R1.3.12).
   */
  deliveryLog: '/delivery-log',
  /** Журнал действий в организации (R2.7.1) — только владельцу. */
  activityLog: '/activity-log',
  /** Площадки организации (R1.3.12). */
  sites: '/sites',
  /** Площадка: её устройства и роли на ней (R1.3.12). */
  site: '/sites/:siteId',
  /** Использование пределов тарифа и подписка (R0.9.6). */
  organization: '/organization',
  /** Свои каналы оповещений (R0.9.6), подписка на push (R0.9.7). */
  channels: '/settings/notifications',
  /**
   * Приём приглашения по ссылке из письма (R0.9.6): путь задаёт сервер
   * (notification email.InvitationPath, R0.4.7) — менять только вместе.
   */
  invitation: '/invitations/:token',
  /** Страница состояния платформы (R1.7.2) — доступна без входа. */
  status: '/status',
} as const;

/** Адрес страницы устройства. */
export function devicePath(deviceId: string): string {
  return PATHS.device.replace(':deviceId', encodeURIComponent(deviceId));
}

/** Адрес карточки тревоги. */
export function alertPath(alertId: string): string {
  return PATHS.alert.replace(':alertId', encodeURIComponent(alertId));
}

/** Адрес страницы площадки. */
export function sitePath(siteId: string): string {
  return PATHS.site.replace(':siteId', encodeURIComponent(siteId));
}

/** Журнал доставки оповещений одной тревоги. */
export function deliveryLogPath(alertId: string): string {
  return `${PATHS.deliveryLog}?${new URLSearchParams({ alertId }).toString()}`;
}

/** Состояние перехода на страницу входа: куда вернуться после входа. */
export interface LoginState {
  from: string;
}
