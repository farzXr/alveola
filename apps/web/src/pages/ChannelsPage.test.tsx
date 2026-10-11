import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import { CSRF_TOKEN, ORG_ID, clearCsrfCookie, member, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const CHANNELS = `/organizations/${ORG_ID}/notifications/channels`;

const email: Schema<'ContactChannel'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f1',
  channel: 'email',
  pushProvider: null,
  maskedAddress: 'v***@example.com',
  verificationStatus: 'verified',
  consentVersion: null,
  consentAt: null,
  verifiedAt: '2026-09-01T08:00:00Z',
};

const push: Schema<'ContactChannel'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f2',
  channel: 'push',
  pushProvider: 'webpush',
  maskedAddress: 'fcm.googleapis.com/…3f9a',
  verificationStatus: 'pending',
  consentVersion: '2026-10-01',
  consentAt: '2026-10-04T09:00:00Z',
  verifiedAt: null,
};

function channelsApi() {
  return mockApi({
    'GET /me': () => json(200, member('viewer')),
    [`GET ${CHANNELS}`]: () => json(200, { items: [email, push], nextCursor: null }),
    // Настройки оповещений (R1.6.4) — по умолчанию.
    [`GET /organizations/${ORG_ID}/notifications/preferences`]: () =>
      json(200, { channels: ['email', 'push'], criticalChannelDuringDnd: 'email' }, { ETag: '"v1"' }),
  });
}

function rowOf(text: string): HTMLElement {
  const row = screen.getByText(text).closest('tr');
  if (row === null) throw new Error(`нет строки ${text}`);
  return row;
}

describe('ChannelsPage', () => {
  it('свои каналы любой роли: адрес учётной записи без удаления, push с согласием', async () => {
    const api = channelsApi();
    renderAt('/settings/notifications');

    expect(await screen.findByText('Эл. почта учётной записи')).toBeInTheDocument();
    const mail = within(rowOf('v***@example.com'));
    expect(mail.getByText('Подтверждён')).toBeInTheDocument();
    expect(mail.getByText('основной канал')).toBeInTheDocument();
    expect(mail.queryByRole('button')).not.toBeInTheDocument();

    const browser = within(rowOf('fcm.googleapis.com/…3f9a'));
    expect(browser.getByText('Push в браузере')).toBeInTheDocument();
    expect(browser.getByText('Ожидает подтверждения')).toBeInTheDocument();
    expect(browser.getByText('согласие 2026-10-01 от 04.10.2026, 09:00:00')).toBeInTheDocument();
    expect(api.calls(`GET ${CHANNELS}`)[0]?.query.get('limit')).toBe('200');
  });

  it('удаляет канал push; перечень перечитывается', async () => {
    const api = channelsApi();
    api.on(`DELETE ${CHANNELS}/${push.id}`, () => noContent());
    renderAt('/settings/notifications');

    const button = await screen.findByRole('button', { name: 'Удалить Push в браузере fcm.googleapis.com/…3f9a' });
    api.on(`GET ${CHANNELS}`, () => json(200, { items: [email], nextCursor: null }));
    await userEvent.click(button);

    await vi.waitFor(() => {
      expect(screen.queryByText('fcm.googleapis.com/…3f9a')).not.toBeInTheDocument();
    });
    expect(api.calls(`DELETE ${CHANNELS}/${push.id}`)[0]?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('409 — причина из detail', async () => {
    const api = channelsApi();
    api.on(`DELETE ${CHANNELS}/${push.id}`, () =>
      problem(409, 'conflict', { detail: 'Адрес учётной записи — гарантированный канал оповещений.' }),
    );
    renderAt('/settings/notifications');

    await userEvent.click(await screen.findByRole('button', { name: /^Удалить Push/ }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Адрес учётной записи — гарантированный канал оповещений.');
  });
});
