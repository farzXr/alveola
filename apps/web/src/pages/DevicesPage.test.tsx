import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { CSRF_TOKEN, ORG_ID, clearCsrfCookie, member, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';
const HALL = '0192f0c8-0000-7000-8000-0000000000a2';
const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;

const room: Schema<'Device'> = {
  deviceId: ROOM,
  serialNumber: 'ALV-0001',
  room: 'Переговорная',
  status: 'bound',
  siteId: null,
  bindingGeneration: 1,
  boundAt: '2026-10-01T08:00:00Z',
};
const hall: Schema<'Device'> = { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 3 };

function devicesApi(user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICES}`]: () => json(200, { items: [room, hall], nextCursor: null }),
    [`GET ${STATUS}`]: () => json(200, { items: [{ deviceId: ROOM, status: 'online' }] }),
  });
}

function rowOf(name: string): HTMLElement {
  const row = screen.getByRole('link', { name }).closest('tr');
  if (row === null) throw new Error(`нет строки ${name}`);
  return row;
}

describe('DevicesPage', () => {
  it('показывает устройства с состоянием связи и ведёт к привязке', async () => {
    const api = devicesApi();
    renderAt('/devices');

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toHaveAttribute('href', `/devices/${ROOM}`);
    const first = within(rowOf('Переговорная'));
    expect(first.getByText('ALV-0001')).toBeInTheDocument();
    expect(first.getByText('в сети')).toBeInTheDocument();
    expect(first.getByText('01.10.2026, 08:00:00')).toBeInTheDocument();
    // Нет в ответе состояний — «нет сведений», а не «не в сети».
    expect(within(rowOf('ALV-0002')).getByText('нет сведений')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Привязать устройство' })).toHaveAttribute('href', '/devices/bind');
    expect(api.unhandled).toEqual([]);
  });

  it('отвязывает после подтверждения и показывает новый код один раз', async () => {
    const api = devicesApi();
    api.on(`DELETE ${DEVICES}/${ROOM}`, () =>
      json(200, { device: { ...room, status: 'unbound', bindingGeneration: 2 }, claimCode: 'ABCDE-FGHJK' }),
    );
    const { queryClient } = renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Отвязать Переговорная' }));
    const dialog = screen.getByRole('dialog', { name: 'Отвязка устройства' });
    expect(dialog).toHaveTextContent('Отвязать устройство «Переговорная» (серийный номер ALV-0001)');
    expect(dialog).toHaveTextContent('Новый код будет показан один раз');
    // До подтверждения запроса нет.
    expect(api.calls(`DELETE ${DEVICES}/${ROOM}`)).toHaveLength(0);

    // После отвязки перечень перезагружается уже без устройства.
    api.on(`GET ${DEVICES}`, () => json(200, { items: [hall], nextCursor: null }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Отвязать' }));

    expect(await screen.findByRole('dialog', { name: 'Устройство отвязано' })).toBeInTheDocument();
    expect(screen.getByLabelText('Новый код привязки')).toHaveTextContent('ABCDE-FGHJK');
    const [unbind] = api.calls(`DELETE ${DEVICES}/${ROOM}`);
    expect(unbind?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(unbind?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    await vi.waitFor(() => {
      expect(screen.queryByRole('link', { name: 'Переговорная' })).not.toBeInTheDocument();
    });

    // Окно с кодом не закрывается случайно: Esc не действует.
    await userEvent.keyboard('{Escape}');
    expect(screen.getByLabelText('Новый код привязки')).toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Код записан' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.queryByText('ABCDE-FGHJK')).not.toBeInTheDocument();
    // Код не остаётся в памяти вкладки: ни в запросах, ни в кэше изменений.
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((q) => q.state.data))).not.toContain('ABCDE');
    await vi.waitFor(() => {
      expect(queryClient.getMutationCache().getAll()).toHaveLength(0);
    });
  });

  it('отказ отвязки — сообщение в окне, устройство остаётся', async () => {
    const api = devicesApi();
    api.on(`DELETE ${DEVICES}/${HALL}`, () => problem(409, 'conflict', { detail: 'Операция нарушает ограничение.' }));
    renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Отвязать ALV-0002' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Отвязать' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Операция нарушает ограничение.');
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }));
    expect(screen.getByRole('link', { name: 'ALV-0002' })).toBeInTheDocument();
  });

  it.each<[Schema<'Role'>]>([['operator'], ['viewer']])('%s: перечень без привязки и отвязки', async (role) => {
    devicesApi(member(role));
    renderAt('/devices');

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Отвязать/ })).not.toBeInTheDocument();
  });

  it('пустой перечень — подсказка, как привязать', async () => {
    const api = devicesApi();
    api.on(`GET ${DEVICES}`, () => json(200, { items: [], nextCursor: null }));
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    renderAt('/devices');

    expect(await screen.findByText(/В организации пока нет устройств/)).toHaveTextContent(
      'по серийному номеру и коду с наклейки',
    );
  });
});
