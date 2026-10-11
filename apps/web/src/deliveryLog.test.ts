import { describe, expect, it } from 'vitest';
import { deliveryReason, deliveryTime, recipientOf, type Delivery } from './deliveryLog.ts';
import type { Member } from './members.ts';

const base: Delivery = {
  id: 'd1',
  alertId: 'a1',
  userId: 'u1',
  channel: 'email',
  maskedAddress: 'a***@example.com',
  status: 'sent',
  attempt: 1,
  sentAt: '2026-10-04T10:00:00Z',
  deliveredAt: null,
};

const anna: Member = { userId: 'u1', email: 'anna@example.com', displayName: 'Анна', role: 'admin', status: 'active' };

describe('deliveryReason', () => {
  it('подавление — по перечню, отказ — текст сервера, успех — без причины', () => {
    expect(deliveryReason({ ...base, status: 'suppressed', suppressionReason: 'alertResolved' })).toBe(
      'тревога закрыта до отправки',
    );
    expect(deliveryReason({ ...base, status: 'suppressed', suppressionReason: 'channelRevoked' })).toBe('канал отозван');
    expect(deliveryReason({ ...base, status: 'failed', failureReason: 'smtp 550' })).toBe('smtp 550');
    expect(deliveryReason(base)).toBeUndefined();
  });
});

describe('deliveryTime', () => {
  it('доставлено, иначе отправлено, иначе null', () => {
    expect(deliveryTime({ ...base, deliveredAt: '2026-10-04T10:00:03Z' })).toBe('2026-10-04T10:00:03Z');
    expect(deliveryTime(base)).toBe('2026-10-04T10:00:00Z');
    expect(deliveryTime({ ...base, sentAt: null })).toBeNull();
  });
});

describe('recipientOf', () => {
  const members = new Map([[anna.userId, anna]]);

  it('участник — по имени; адресат без пользователя — приглашённый', () => {
    expect(recipientOf(base, members)).toEqual({ name: 'Анна' });
    expect(recipientOf({ ...base, userId: null }, members)).toEqual({
      name: 'Приглашённый',
      note: 'ещё не участник организации',
    });
  });

  it('нет в перечне — бывший участник; перечень ещё грузится — без вывода', () => {
    expect(recipientOf({ ...base, userId: 'u9' }, members).name).toBe('Бывший участник');
    expect(recipientOf({ ...base, userId: 'u9' }, undefined)).toEqual({ name: '…' });
  });

  it('перечень недоступен (роль только на площадках) — свой адресат «Вы», прочие без имён', () => {
    expect(recipientOf(base, null, 'u1')).toEqual({ name: 'Вы' });
    expect(recipientOf({ ...base, userId: 'u9' }, null, 'u1')).toEqual({ name: 'Участник организации' });
    expect(recipientOf({ ...base, userId: null }, null, 'u1').name).toBe('Приглашённый');
  });
});
