import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITES,
  SITE_A,
  SITE_B,
  clearCsrfCookie,
  member,
  owner,
  setCsrfCookie,
  siteA,
  siteB,
  siteMember,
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

const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';
const HALL = '0192f0c8-0000-7000-8000-0000000000a2';
const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;

const room: Schema<'Device'> = {
  deviceId: ROOM,
  serialNumber: 'ALV-0001',
  room: 'Переговорная',
  status: 'bound',
  siteId: SITE_A,
  bindingGeneration: 1,
  boundAt: '2026-10-01T08:00:00Z',
};
const hall: Schema<'Device'> = { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 3 };

function devicesApi(user: Schema<'CurrentUser'> = owner, items: Schema<'Device'>[] = [room, hall]) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICES}`]: () => json(200, { items, nextCursor: null }),
    [`GET ${STATUS}`]: () => json(200, { items: [{ deviceId: ROOM, status: 'online' }] }),
    [`GET ${SITES}`]: () => json(200, sitesList(siteA, siteB)),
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
    // Площадка — по имени из перечня площадок; нераспределённое — «Не закреплено».
    expect(await first.findByText('Корпус А')).toBeInTheDocument();
    expect(within(rowOf('ALV-0002')).getByText('Не закреплено')).toBeInTheDocument();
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

  it.each<[Schema<'Role'>]>([['operator'], ['viewer']])('%s: перечень без привязки, площадки и отвязки', async (role) => {
    devicesApi(member(role));
    renderAt('/devices');

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Отвязать/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Площадка/ })).not.toBeInTheDocument();
  });

  it('отбор по площадке и нераспределённым', async () => {
    devicesApi();
    renderAt('/devices');

    const filter = await screen.findByRole('combobox', { name: 'Площадка' });
    expect(within(filter).getAllByRole('option').map((o) => o.textContent)).toEqual([
      'Все площадки',
      'Корпус А',
      'Корпус Б',
      'Не закреплено',
    ]);
    await userEvent.selectOptions(filter, SITE_A);
    expect(screen.getByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'ALV-0002' })).not.toBeInTheDocument();

    await userEvent.selectOptions(filter, 'unassigned');
    expect(screen.queryByRole('link', { name: 'Переговорная' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'ALV-0002' })).toBeInTheDocument();

    await userEvent.selectOptions(filter, SITE_B);
    expect(screen.getByText('Устройств с такой площадкой нет.')).toBeInTheDocument();
  });

  it('US-206: закрепляет за площадкой и открепляет', async () => {
    const api = devicesApi();
    api.on(`PUT ${DEVICES}/${HALL}/site`, () => json(200, { ...hall, siteId: SITE_B }));
    api.on(`DELETE ${DEVICES}/${ROOM}/site`, () => json(200, { ...room, siteId: null }));
    renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Площадка ALV-0002' }));
    let dialog = screen.getByRole('dialog', { name: 'Площадка устройства' });
    expect(dialog).toHaveTextContent('Устройство «ALV-0002» не закреплено ни за одной площадкой.');
    const target = within(dialog).getByRole('combobox', { name: 'Площадка' });
    // Нераспределённое открепить нельзя — только выбрать площадку.
    expect(within(target).getAllByRole('option').map((o) => o.textContent)).toEqual(['Корпус А', 'Корпус Б']);
    await userEvent.selectOptions(target, SITE_B);
    api.on(`GET ${DEVICES}`, () => json(200, { items: [room, { ...hall, siteId: SITE_B }], nextCursor: null }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Закрепить' }));

    await vi.waitFor(() => {
      expect(within(rowOf('ALV-0002')).getByText('Корпус Б')).toBeInTheDocument();
    });
    const [put] = api.calls(`PUT ${DEVICES}/${HALL}/site`);
    expect(put?.body).toEqual({ siteId: SITE_B });
    expect(put?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(put?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    // Число устройств площадок перечитывается.
    expect(api.calls(`GET ${SITES}`).length).toBeGreaterThan(1);

    await userEvent.click(screen.getByRole('button', { name: 'Площадка Переговорная' }));
    dialog = screen.getByRole('dialog', { name: 'Площадка устройства' });
    expect(dialog).toHaveTextContent('закреплено за площадкой «Корпус А»');
    await userEvent.selectOptions(within(dialog).getByRole('combobox', { name: 'Площадка' }), '');
    expect(dialog).toHaveTextContent('Устройство станет нераспределённым');
    // У владельца роль организации: доступ к нераспределённому остаётся.
    expect(within(dialog).queryByText('Вы потеряете доступ к устройству')).not.toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Открепить' }));
    await vi.waitFor(() => {
      expect(api.calls(`DELETE ${DEVICES}/${ROOM}/site`)).toHaveLength(1);
    });
  });

  it('площадка не найдена (422 /siteId) — под выбором площадки', async () => {
    const api = devicesApi();
    api.on(`PUT ${DEVICES}/${HALL}/site`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/siteId', detail: 'площадка не найдена', code: 'not-found' }],
      }),
    );
    renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Площадка ALV-0002' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Закрепить' }));
    expect(await screen.findByText('площадка не найдена')).toBeInTheDocument();
  });

  it('US-207: администратор площадки управляет только устройствами своей площадки', async () => {
    const other: Schema<'Device'> = { ...hall, room: 'Склад', siteId: SITE_B };
    const api = devicesApi(
      siteMember([
        { siteId: SITE_A, siteName: 'Корпус А', role: 'admin' },
        { siteId: SITE_B, siteName: 'Корпус Б', role: 'viewer' },
      ]),
      [room, other],
    );
    renderAt('/devices');

    expect(await screen.findByRole('button', { name: 'Отвязать Переговорная' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Площадка Переговорная' })).toBeInTheDocument();
    // На корпусе Б — наблюдатель: устройство видно, действий нет.
    expect(screen.getByRole('link', { name: 'Склад' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Отвязать Склад' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Площадка Склад' })).not.toBeInTheDocument();
    // Привязка — право организации; нераспределённые роли площадки не видны.
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
    expect(
      within(screen.getByRole('combobox', { name: 'Площадка' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).not.toContain('Не закреплено');

    // Перенести можно только на площадку, где он администратор: на Б —
    // нельзя, остаётся открепить — с предупреждением о потере доступа.
    await userEvent.click(screen.getByRole('button', { name: 'Площадка Переговорная' }));
    const dialog = screen.getByRole('dialog', { name: 'Площадка устройства' });
    expect(
      within(within(dialog).getByRole('combobox', { name: 'Площадка' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Не закреплено (открепить)']);
    expect(within(dialog).getByRole('alert')).toHaveTextContent('Вы потеряете доступ к устройству');
    expect(api.unhandled).toEqual([]);
  });

  it('роль только на площадках, устройств нет — подсказка без привязки', async () => {
    const api = devicesApi(siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]), []);
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    renderAt('/devices');

    expect(await screen.findByText(/На ваших площадках пока нет устройств/)).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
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
