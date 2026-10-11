import { describe, expect, it } from 'vitest';
import { usagePercent, usageRows, warningText, type UsageReport } from './usage.ts';

const report: UsageReport = {
  deviceCount: 8,
  deviceLimit: 10,
  userCount: 3,
  userLimit: 5,
  pendingInvitationCount: 0,
  siteCount: 1,
  siteLimit: 1,
  warnings: [
    { resource: 'devices', current: 8, limit: 10, utilization: 0.8, exhausted: false },
    { resource: 'sites', current: 1, limit: 1, utilization: 1, exhausted: true },
  ],
};

describe('usageRows', () => {
  it('устройства, пользователи, площадки с предупреждениями сервера', () => {
    const rows = usageRows(report);
    expect(rows.map((r) => [r.label, r.current, r.limit, r.warning?.exhausted])).toEqual([
      ['Устройства', 8, 10, false],
      ['Пользователи', 3, 5, undefined],
      ['Площадки', 1, 1, true],
    ]);
    expect(rows[1]?.note).toBe('участники организации');
  });

  it('места пользователей включают приглашения', () => {
    const [, users] = usageRows({ ...report, userCount: 4, pendingInvitationCount: 2 });
    expect(users?.note).toBe('участники и приглашения, ожидающие ответа (2)');
  });
});

describe('usagePercent', () => {
  it.each([
    [8, 10, 80],
    [12, 10, 100],
    [0, 0, 0],
    [1, 0, 100],
    [1, 3, 33],
  ])('%i из %i — %i %%', (current, limit, percent) => {
    expect(usagePercent(current, limit)).toBe(percent);
  });
});

describe('warningText', () => {
  it('80 % лимита — с округлением вниз; предел — отдельным текстом', () => {
    expect(warningText({ resource: 'devices', current: 8, limit: 10, utilization: 0.8, exhausted: false })).toBe(
      'Использовано 80 % лимита: 8 из 10.',
    );
    expect(warningText({ resource: 'users', current: 9, limit: 10, utilization: 0.999, exhausted: false })).toBe(
      'Использовано 99 % лимита: 9 из 10.',
    );
    expect(warningText({ resource: 'users', current: 5, limit: 5, utilization: 1, exhausted: true })).toMatch(
      /^Достигнут предел тарифа: 5 из 5\./,
    );
  });
});
