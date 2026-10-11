import type { Schema } from '@alveola/api-client';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITES,
  SITE_A,
  clearCsrfCookie,
  member,
  owner,
  setCsrfCookie,
  siteA,
  siteB,
  sitesList,
} from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const DEVICE_ID = '0192f0c8-0000-7000-8000-0000000000a4';
const DEVICES = `/organizations/${ORG_ID}/devices`;

const bound: Schema<'Device'> = {
  deviceId: DEVICE_ID,
  serialNumber: 'ALV-0042',
  room: 'Склад',
  status: 'bound',
  siteId: null,
  bindingGeneration: 1,
};

function bindApi(respond: () => Response, user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`POST ${DEVICES}`]: respond,
    // Страница устройства после привязки.
    [`GET ${DEVICES}/${DEVICE_ID}`]: () => json(200, bound),
    [`GET /organizations/${ORG_ID}/rules`]: () => json(200, { items: [], nextCursor: null }),
    [`GET ${DEVICES}/${DEVICE_ID}/telemetry/history`]: () =>
      json(200, { deviceId: DEVICE_ID, resolution: 'hour', aqiFormulaVersions: [], comparable: true, points: [] }),
  });
}

async function fill(serial: string, code: string, room?: string) {
  await userEvent.type(await screen.findByLabelText('Серийный номер'), serial);
  await userEvent.type(screen.getByLabelText('Код привязки'), code);
  if (room !== undefined) await userEvent.type(screen.getByLabelText('Помещение'), room);
  await userEvent.click(screen.getByRole('button', { name: 'Привязать' }));
}

describe('BindDevicePage', () => {
  it('закрепляет за выбранной площадкой сразу при привязке (FR-54)', async () => {
    const api = bindApi(() => json(201, { ...bound, siteId: SITE_A }));
    api.on(`GET ${SITES}`, () => json(200, sitesList(siteA, siteB)));
    renderAt('/devices/bind');

    const site = await screen.findByRole('combobox', { name: 'Площадка' });
    expect(site).toHaveValue('');
    await userEvent.selectOptions(site, SITE_A);
    await fill('ALV-0042', 'ABCDE-FGHJK');

    expect(await screen.findByRole('heading', { name: 'Склад' })).toBeInTheDocument();
    expect(api.calls(`POST ${DEVICES}`)[0]?.body).toEqual({
      serialNumber: 'ALV-0042',
      claimCode: 'ABCDEFGHJK',
      siteId: SITE_A,
    });
  });

  it('привязывает по серийному номеру и коду и открывает страницу устройства', async () => {
    const api = bindApi(() => json(201, bound));
    const { router } = renderAt('/devices/bind');

    // Код переписан с наклейки как есть: строчные, дефис, O вместо 0.
    await fill(' ALV-0042 ', 'abcde-fghjo', 'Склад');

    expect(await screen.findByRole('heading', { name: 'Склад' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe(`/devices/${DEVICE_ID}`);
    const [post] = api.calls(`POST ${DEVICES}`);
    expect(post?.body).toEqual({ serialNumber: 'ALV-0042', claimCode: 'ABCDEFGHJ0', room: 'Склад' });
    expect(post?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(post?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('не отправляет запрос с кодом неверного формата', async () => {
    const api = bindApi(() => json(201, bound));
    renderAt('/devices/bind');

    await fill('ALV-0042', 'ABCDE-FGHJ');

    expect(screen.getByText(/Код привязки — 10 символов с наклейки/)).toBeInTheDocument();
    await userEvent.clear(screen.getByLabelText('Серийный номер'));
    await userEvent.click(screen.getByRole('button', { name: 'Привязать' }));
    expect(screen.getByText('Укажите серийный номер с корпуса')).toBeInTheDocument();
    expect(api.calls(`POST ${DEVICES}`)).toHaveLength(0);
  });

  it('404 — одно сообщение на все причины: нет устройства, чужое, неверный код, блокировка', async () => {
    bindApi(() => problem(404, 'not-found', { detail: 'Ресурс не найден или недоступен.' }));
    renderAt('/devices/bind');

    await fill('ALV-9999', 'ABCDEFGHJK');

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Проверьте серийный номер и код привязки');
    expect(alert).toHaveTextContent('уже привязано к другой организации');
    expect(alert).toHaveTextContent('временно заблокирована после пяти неудачных попыток');
  });

  it('429 quota-exceeded — исчерпанный предел по полю quota', async () => {
    bindApi(() =>
      problem(429, 'quota-exceeded', {
        detail: 'Лимит тарифа исчерпан.',
        quota: { resource: 'devices', current: 3, limit: 3 },
      }),
    );
    renderAt('/devices/bind');

    await fill('ALV-0042', 'ABCDEFGHJK');

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Достигнут предел тарифа: устройств в организации — 3 из 3.',
    );
  });

  it('409 — причина отказа из detail', async () => {
    bindApi(() => problem(409, 'conflict', { detail: 'Подтвердите адрес владельца, чтобы привязывать устройства.' }));
    renderAt('/devices/bind');

    await fill('ALV-0042', 'ABCDEFGHJK');

    expect(await screen.findByRole('alert')).toHaveTextContent('Подтвердите адрес владельца');
  });

  it('422 — нарушение под полем помещения', async () => {
    bindApi(() =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/room', detail: 'подпись помещения — до 100 символов', code: 'too-long' }],
      }),
    );
    renderAt('/devices/bind');

    await fill('ALV-0042', 'ABCDEFGHJK', 'Цех');

    expect(await screen.findByText('подпись помещения — до 100 символов')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('422 /claimCode — под полем кода', async () => {
    bindApi(() =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/claimCode', detail: 'код привязки — 10 символов с корпуса устройства' }],
      }),
    );
    renderAt('/devices/bind');

    await fill('ALV-0042', 'ABCDEFGHJK');

    expect(await screen.findByText('код привязки — 10 символов с корпуса устройства')).toBeInTheDocument();
  });

  it('оператору форма не показывается', async () => {
    bindApi(() => json(201, bound), member('operator'));
    renderAt('/devices/bind');

    expect(await screen.findByRole('alert')).toHaveTextContent('Привязывать устройства могут владелец и администраторы');
    expect(screen.queryByLabelText('Код привязки')).not.toBeInTheDocument();
  });
});
