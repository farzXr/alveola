// Подписи ролей по-русски (SA/10-role-policy.md): роли организации
// (измерение 1) и роли на площадке (измерение 2). Отдельный модуль: их
// показывает и макет приложения (начальная загрузка), и ленивые экраны, а
// модули участников и площадок тянут за собой запросы, которые начальной
// загрузке не нужны.
import type { OrgRole, SiteRole } from './permissions.ts';

export interface RoleInfo {
  label: string;
  description: string;
}

/** Роли организации. */
export const ROLES: Record<OrgRole, RoleInfo> = {
  owner: { label: 'Владелец', description: 'всё, включая подписку, роли владельцев и данные организации' },
  admin: { label: 'Администратор', description: 'устройства, правила, участники (кроме владельцев)' },
  operator: { label: 'Дежурный', description: 'просмотр и подтверждение тревог' },
  viewer: { label: 'Наблюдатель', description: 'только просмотр' },
};

/** Роли на площадке; владельца на площадке нет (FR-60). */
export const SITE_ROLE_LABELS: Record<SiteRole, RoleInfo> = {
  admin: { label: 'Администратор площадки', description: 'устройства и правила площадки, её название' },
  operator: { label: 'Дежурный площадки', description: 'просмотр и подтверждение тревог площадки' },
  viewer: { label: 'Наблюдатель площадки', description: 'только просмотр площадки' },
};
