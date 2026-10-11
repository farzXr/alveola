import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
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

const USAGE = `/organizations/${ORG_ID}/usage`;
const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;
const RULES = `/organizations/${ORG_ID}/rules`;
const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';

const usage: Schema<'UsageReport'> = {
  plan: 'basic',
  deviceCount: 1,
  deviceLimit: 10,
  userCount: 2,
  userLimit: 5,
  siteCount: 2,
  siteLimit: 3,
  warnings: [],
};

function sitesApi(user: Schema<'CurrentUser'> = owner, items: Schema<'Site'>[] = [siteA, siteB]) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${SITES}`]: () => json(200, sitesList(...items)),
    [`GET ${USAGE}`]: () => json(200, usage),
  });
}

function rowOf(name: string): HTMLElement {
  const row = screen.getByRole('link', { name }).closest('tr');
  if (row === null) throw new Error(`нет строки ${name}`);
  return row;
}

describe('SitesPage', () => {
  it('владелец: перечень с числом устройств, создание и занятые места', async () => {
    const api = sitesApi(owner, [{ ...siteA, description: 'ул. Ленина, 1' }, siteB]);
    renderAt('/sites');

    expect(await screen.findByRole('link', { name: 'Корпус А' })).toHaveAttribute('href', `/sites/${SITE_A}`);
    expect(within(rowOf('Корпус А')).getByText('ул. Ленина, 1')).toBeInTheDocument();
    expect(within(rowOf('Корпус А')).getByText('1')).toBeInTheDocument();
    expect(within(rowOf('Корпус Б')).getByRole('button', { name: 'Переименовать Корпус Б' })).toBeInTheDocument();
    expect(within(rowOf('Корпус Б')).getByRole('button', { name: 'Удалить Корпус Б' })).toBeInTheDocument();
    expect(await screen.findByText('Создано площадок: 2 из 3.')).toBeInTheDocument();
    expect(api.unhandled).toEqual([]);
  });

  it('создаёт площадку: тело, заголовки, перечень и места перечитываются', async () => {
    const api = sitesApi();
    const created: Schema<'Site'> = { siteId: '0192f0c8-0000-7000-8000-00000000005c', name: 'Корпус В', deviceCount: 0 };
    api.on(`POST ${SITES}`, () => json(201, created));
    renderAt('/sites');

    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }));
    expect(screen.getByText('Укажите название площадки')).toBeInTheDocument();
    expect(api.calls(`POST ${SITES}`)).toHaveLength(0);

    await userEvent.type(screen.getByRole('textbox', { name: 'Название' }), ' Корпус В ');
    api.on(`GET ${SITES}`, () => json(200, sitesList(siteA, siteB, created)));
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }));

    expect(await screen.findByRole('status')).toHaveTextContent('Площадка «Корпус В» создана');
    const [post] = api.calls(`POST ${SITES}`);
    expect(post?.body).toEqual({ name: 'Корпус В' });
    expect(post?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(post?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(await screen.findByRole('link', { name: 'Корпус В' })).toBeInTheDocument();
    await vi.waitFor(() => {
      expect(api.calls(`GET ${USAGE}`)).toHaveLength(2);
    });
  });

  it('409 — имя занято (detail сервера); 429 — предел площадок по полю quota (US-214)', async () => {
    const api = sitesApi();
    api.on(`POST ${SITES}`, () => problem(409, 'conflict', { detail: 'Площадка с таким именем уже есть в организации.' }));
    renderAt('/sites');

    await userEvent.type(await screen.findByRole('textbox', { name: 'Название' }), 'Корпус А');
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }));
    expect(await screen.findByText('Площадка с таким именем уже есть в организации.')).toBeInTheDocument();

    api.on(`POST ${SITES}`, () =>
      problem(429, 'quota-exceeded', { detail: 'Исчерпан предел.', quota: { resource: 'sites', current: 3, limit: 3 } }),
    );
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }));
    expect(await screen.findByText(/Достигнут предел тарифа: площадок — 3 из 3/)).toBeInTheDocument();
  });

  it('переименовывает с If-Match из ETag карточки; в теле — только изменённое', async () => {
    const api = sitesApi();
    api.on(`GET ${SITES}/${SITE_B}`, () => json(200, siteB, { ETag: '"v1"' }));
    api.on(`PATCH ${SITES}/${SITE_B}`, () => json(200, { ...siteB, name: 'Корпус Б (склад)' }, { ETag: '"v2"' }));
    renderAt('/sites');

    await userEvent.click(await screen.findByRole('button', { name: 'Переименовать Корпус Б' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Переименование площадки' }));
    const name = await dialog.findByRole('textbox', { name: 'Название' });
    expect(name).toHaveValue('Корпус Б');
    await userEvent.clear(name);
    await userEvent.type(name, 'Корпус Б (склад)');
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    const [patch] = api.calls(`PATCH ${SITES}/${SITE_B}`);
    expect(patch?.headers.get('If-Match')).toBe('"v1"');
    expect(patch?.body).toEqual({ name: 'Корпус Б (склад)' });
    expect(patch?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('412 — перечитывает площадку, показывает чужое изменение, повтор — с новым ETag', async () => {
    const api = sitesApi();
    let version = 1;
    api.on(`GET ${SITES}/${SITE_B}`, () =>
      version === 1 ? json(200, siteB, { ETag: '"v1"' }) : json(200, { ...siteB, name: 'Склад' }, { ETag: '"v2"' }),
    );
    api.on(`PATCH ${SITES}/${SITE_B}`, (request) => {
      if (request.headers.get('If-Match') === '"v1"') {
        version = 2;
        return problem(412, 'precondition-failed', { detail: 'Ресурс изменён другим запросом.' });
      }
      return json(200, { ...siteB, name: 'Склад №2' }, { ETag: '"v3"' });
    });
    renderAt('/sites');

    await userEvent.click(await screen.findByRole('button', { name: 'Переименовать Корпус Б' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Переименование площадки' }));
    const name = await dialog.findByRole('textbox', { name: 'Название' });
    await userEvent.clear(name);
    await userEvent.type(name, 'Корпус Бэ');
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    expect(await dialog.findByText('Площадку изменили, пока вы её редактировали')).toBeInTheDocument();
    expect(dialog.getByText('название: «Корпус Б» → «Склад»')).toBeInTheDocument();
    // Форма заполнена текущей версией.
    expect(dialog.getByRole('textbox', { name: 'Название' })).toHaveValue('Склад');

    const fresh = dialog.getByRole('textbox', { name: 'Название' });
    await userEvent.clear(fresh);
    await userEvent.type(fresh, 'Склад №2');
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));
    await vi.waitFor(() => {
      expect(api.calls(`PATCH ${SITES}/${SITE_B}`)).toHaveLength(2);
    });
    expect(api.calls(`PATCH ${SITES}/${SITE_B}`)[1]?.headers.get('If-Match')).toBe('"v2"');
  });

  it('удаляет пустую площадку после подтверждения', async () => {
    const api = sitesApi();
    api.on(`DELETE ${SITES}/${SITE_B}`, () => noContent());
    renderAt('/sites');

    await userEvent.click(await screen.findByRole('button', { name: 'Удалить Корпус Б' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Удаление площадки' }));
    expect(dialog.getByText('Удалить площадку «Корпус Б»?')).toBeInTheDocument();
    expect(api.calls(`DELETE ${SITES}/${SITE_B}`)).toHaveLength(0);
    api.on(`GET ${SITES}`, () => json(200, sitesList(siteA)));
    await userEvent.click(dialog.getByRole('button', { name: 'Удалить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('link', { name: 'Корпус Б' })).not.toBeInTheDocument();
    });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.calls(`DELETE ${SITES}/${SITE_B}`)[0]?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('US-206: удаление площадки с устройствами отклонено — перечень устройств со ссылками (FR-59)', async () => {
    const api = sitesApi();
    api.on(`DELETE ${SITES}/${SITE_A}`, () =>
      problem(409, 'site-not-empty', {
        detail: 'На площадку ссылаются устройства или правила: открепите их, затем удалите площадку.',
        blockingReferences: [{ resourceType: 'device', resourceId: ROOM }],
      }),
    );
    api.on(`GET ${DEVICES}`, () =>
      json(200, {
        items: [
          {
            deviceId: ROOM,
            serialNumber: 'ALV-0001',
            room: 'Переговорная',
            status: 'bound',
            siteId: SITE_A,
            bindingGeneration: 1,
          },
        ],
        nextCursor: null,
      }),
    );
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    api.on(`GET ${RULES}`, () => json(200, { items: [], nextCursor: null }));
    renderAt('/sites');

    await userEvent.click(await screen.findByRole('button', { name: 'Удалить Корпус А' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Удаление площадки' }));
    await userEvent.click(dialog.getByRole('button', { name: 'Удалить' }));

    const alert = within(await dialog.findByRole('alert'));
    expect(alert.getByText('Площадка не удалена: на неё ссылаются')).toBeInTheDocument();
    expect(alert.getByText(/открепите их, затем удалите площадку/)).toBeInTheDocument();
    expect(alert.getByText('Закреплённые устройства (1):')).toBeInTheDocument();
    expect(await alert.findByRole('link', { name: 'Переговорная' })).toHaveAttribute('href', `/devices/${ROOM}`);
    // Окно остаётся открытым: администратор видит, что открепить.
    expect(screen.getByRole('dialog', { name: 'Удаление площадки' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Корпус А' })).toBeInTheDocument();
  });

  it('администратор площадки: свои площадки, переименование своей, без создания и удаления', async () => {
    const api = sitesApi(
      siteMember([
        { siteId: SITE_A, siteName: 'Корпус А', role: 'admin' },
        { siteId: SITE_B, siteName: 'Корпус Б', role: 'viewer' },
      ]),
    );
    renderAt('/sites');

    expect(await screen.findByRole('link', { name: 'Корпус А' })).toBeInTheDocument();
    expect(within(rowOf('Корпус А')).getByText('Администратор площадки')).toBeInTheDocument();
    expect(within(rowOf('Корпус Б')).getByText('Наблюдатель площадки')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Переименовать Корпус А' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Переименовать Корпус Б' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Удалить/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Новая площадка' })).not.toBeInTheDocument();
    // Использование тарифа — organization.view: роли площадки не запрашивается.
    expect(api.calls(`GET ${USAGE}`)).toHaveLength(0);
  });

  it.each<[Schema<'Role'>]>([['operator'], ['viewer']])('%s организации: только перечень', async (role) => {
    sitesApi(member(role), []);
    renderAt('/sites');

    expect(await screen.findByText(/Площадок пока нет\. Площадки создают владелец и администраторы/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Создать' })).not.toBeInTheDocument();
  });
});
