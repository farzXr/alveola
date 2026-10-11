import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, clearCsrfCookie, member, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const CHANNELS = `/organizations/${ORG_ID}/notifications/channels`;
const PREFS = `/organizations/${ORG_ID}/notifications/preferences`;
const defaults = { channels: ['email', 'push'], criticalChannelDuringDnd: 'email' };

function prefsApi() {
  return mockApi({
    'GET /me': () => json(200, member('viewer')),
    [`GET ${CHANNELS}`]: () => json(200, { items: [], nextCursor: null }),
    [`GET ${PREFS}`]: () => json(200, defaults, { ETag: '"v1"' }),
  });
}

describe('PreferencesSection', () => {
  it('включает «Не беспокоить» и сохраняет настройки целиком с If-Match', async () => {
    const api = prefsApi();
    const saved = {
      channels: ['email'],
      doNotDisturb: { from: '22:00', to: '07:00', timezone: 'Europe/Moscow' },
      criticalChannelDuringDnd: 'email',
    };
    api.on(`PUT ${PREFS}`, () => json(200, saved, { ETag: '"v2"' }));
    renderAt('/settings/notifications');

    expect(await screen.findByRole('checkbox', { name: 'Эл. почта' })).toBeChecked();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Push в браузере' }));
    await userEvent.click(screen.getByRole('switch', { name: /Не беспокоить/ }));
    expect(screen.getByRole('textbox', { name: 'С' })).toHaveValue('22:00');
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('Настройки сохранены.')).toBeInTheDocument();
    const call = api.calls(`PUT ${PREFS}`)[0];
    expect(call?.headers.get('If-Match')).toBe('"v1"');
    expect(call?.body).toMatchObject({ channels: ['email'], doNotDisturb: { from: '22:00', to: '07:00' }, criticalChannelDuringDnd: 'email' });
  });

  it('400 — канал без контакта, detail сервера', async () => {
    const api = prefsApi();
    api.on(`PUT ${PREFS}`, () =>
      problem(400, 'bad-request', { detail: 'Для канала «push» нет подтверждённого контакта: сначала добавьте и подтвердите его.' }),
    );
    renderAt('/settings/notifications');

    await userEvent.click(await screen.findByRole('button', { name: 'Сохранить' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('нет подтверждённого контакта');
  });

  it('412 — настройки изменены в другом окне: перечитываются', async () => {
    const api = prefsApi();
    api.on(`PUT ${PREFS}`, () => {
      api.on(`GET ${PREFS}`, () => json(200, { channels: ['email'], criticalChannelDuringDnd: 'email' }, { ETag: '"v3"' }));
      return problem(412, 'precondition-failed', { detail: 'Настройки изменены в другом окне.' });
    });
    renderAt('/settings/notifications');

    await userEvent.click(await screen.findByRole('button', { name: 'Сохранить' }));
    expect(await screen.findByText('Настройки изменены в другом окне')).toBeInTheDocument();
    await vi.waitFor(() => {
      expect(screen.getByRole('checkbox', { name: 'Push в браузере' })).not.toBeChecked();
    });
  });

  it('422 — неверное время окна под полем', async () => {
    const api = prefsApi();
    api.on(`GET ${PREFS}`, () =>
      json(200, { ...defaults, doNotDisturb: { from: '22:00', to: '07:00', timezone: 'UTC' } }, { ETag: '"v1"' }),
    );
    api.on(`PUT ${PREFS}`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/doNotDisturb/to', detail: 'окно не может начинаться и заканчиваться в одно время', code: 'invalid-value' }],
      }),
    );
    renderAt('/settings/notifications');

    const to = await screen.findByRole('textbox', { name: 'До' });
    await userEvent.clear(to);
    await userEvent.type(to, '22:00');
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }));
    expect(await screen.findByText('окно не может начинаться и заканчиваться в одно время')).toBeInTheDocument();
  });
});
