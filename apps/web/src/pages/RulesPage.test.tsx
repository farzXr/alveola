import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ThresholdRule } from '../rules.ts';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITE_A,
  SITE_B,
  clearCsrfCookie,
  member,
  owner,
  setCsrfCookie,
  siteMember,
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
const RULE_ID = '0192f0c8-0000-7000-8000-0000000000b1';
const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;
const RULES = `/organizations/${ORG_ID}/rules`;
const RULE = `${RULES}/${RULE_ID}`;

const devices: Schema<'Device'>[] = [
  { deviceId: ROOM, serialNumber: 'ALV-0001', room: 'Переговорная', status: 'bound', siteId: null, bindingGeneration: 1 },
  { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 1 },
];

const co2: ThresholdRule = {
  id: RULE_ID,
  scope: 'device',
  deviceId: ROOM,
  metric: 'co2Ppm',
  operator: 'gt',
  value: 1000,
  hysteresisValue: 900,
  forDurationSec: 60,
  repeatIntervalSec: 900,
  severity: 'warning',
  enabled: true,
  effectiveSiteId: null,
  createdAt: '2026-10-04T10:00:00Z',
};

const humidity: ThresholdRule = {
  ...co2,
  id: '0192f0c8-0000-7000-8000-0000000000b2',
  deviceId: HALL,
  metric: 'humidityPct',
  operator: 'lt',
  value: 30,
  hysteresisValue: null,
  forDurationSec: 0,
  repeatIntervalSec: 0,
  severity: 'info',
  enabled: false,
};

function rulesApi(
  user: Schema<'CurrentUser'> = owner,
  rules: ThresholdRule[] = [co2, humidity],
  items: Schema<'Device'>[] = devices,
) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICES}`]: () => json(200, { items, nextCursor: null }),
    [`GET ${STATUS}`]: () => json(200, { items: [] }),
    [`GET ${RULES}`]: (request) => {
      const deviceId = new URL(request.url).searchParams.get('deviceId');
      const items = rules.filter((r) => deviceId === null || (r.scope === 'device' && r.deviceId === deviceId));
      return json(200, { items, nextCursor: null });
    },
  });
}

/** Строка таблицы правил по тексту условия. */
function ruleRow(condition: string): HTMLElement {
  const row = screen.getByText(condition).closest('tr');
  if (row === null) throw new Error(`нет строки ${condition}`);
  return row;
}

describe('RulesPage', () => {
  it('показывает правила всех устройств; фильтр запрашивает правила устройства', async () => {
    const api = rulesApi();
    renderAt('/rules');

    expect(await screen.findByText('CO₂ > 1 000 ppm')).toBeInTheDocument();
    const first = within(ruleRow('CO₂ > 1 000 ppm'));
    expect(first.getByText('Переговорная')).toBeInTheDocument();
    expect(first.getByText('Предупреждение')).toBeInTheDocument();
    expect(first.getByText('возврат 900 ppm · выдержка 60 с · каждые 15 мин')).toBeInTheDocument();
    // Значения по умолчанию названы явно; выключенное правило помечено.
    const second = within(ruleRow('Влажность < 30 %'));
    expect(second.getByText('ALV-0002')).toBeInTheDocument();
    expect(second.getByText('выключено')).toBeInTheDocument();
    expect(second.getByText('возврат 31,5 % (по умолчанию) · выдержка 0 с · не напоминать')).toBeInTheDocument();

    await userEvent.selectOptions(screen.getByLabelText('Устройство'), 'ALV-0002');

    await vi.waitFor(() => {
      expect(screen.queryByText('CO₂ > 1 000 ppm')).not.toBeInTheDocument();
    });
    expect(screen.getByText('Влажность < 30 %')).toBeInTheDocument();
    expect(api.calls(`GET ${RULES}`).map((c) => c.query.get('deviceId'))).toEqual([null, HALL]);
    expect(api.unhandled).toEqual([]);
  });

  it('создаёт правило для выбранного устройства: подписи и значения по умолчанию', async () => {
    const api = rulesApi();
    api.on(`POST ${RULES}`, () => json(201, { ...humidity, id: '0192f0c8-0000-7000-8000-0000000000b3' }));
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: 'Добавить правило' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Новое правило' }));
    // Предложено: CO₂ выше 1000 ppm; пустые поля — значения по умолчанию.
    expect(dialog.getByLabelText('Порог')).toHaveValue('1000');
    expect(dialog.getByLabelText('Значение возврата (гистерезис)')).toHaveAttribute('placeholder', 'по умолчанию 950 ppm');
    expect(dialog.getByLabelText('Выдержка до срабатывания, с')).toHaveAttribute('placeholder', 'по умолчанию 60');
    expect(dialog.getByLabelText('Напоминать каждые, мин')).toHaveAttribute('placeholder', 'по умолчанию 15');

    await userEvent.selectOptions(dialog.getByLabelText('Устройство'), 'ALV-0002');
    await userEvent.selectOptions(dialog.getByLabelText('Показатель'), 'Температура, °C');
    // Порог не трогали — предложен порог нового показателя.
    expect(dialog.getByLabelText('Порог')).toHaveValue('26');
    await userEvent.selectOptions(dialog.getByLabelText('Критичность'), 'Критично');
    await userEvent.type(dialog.getByLabelText('Значение возврата (гистерезис)'), '25,5');
    await userEvent.type(dialog.getByLabelText('Напоминать каждые, мин'), '0');
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    const [post] = api.calls(`POST ${RULES}`);
    expect(post?.body).toEqual({
      scope: 'device',
      deviceId: HALL,
      metric: 'temperatureC',
      operator: 'gt',
      value: 26,
      hysteresisValue: 25.5,
      forDurationSec: null,
      repeatIntervalSec: 0,
      severity: 'critical',
    });
    expect(post?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    // Перечень перечитан после создания.
    expect(api.calls(`GET ${RULES}`)).toHaveLength(2);
  });

  it('проверяет форму до запроса: напоминание чаще 5 мин, возврат по ту сторону порога', async () => {
    const api = rulesApi();
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: 'Добавить правило' }));
    const dialog = within(screen.getByRole('dialog'));
    await userEvent.type(dialog.getByLabelText('Значение возврата (гистерезис)'), '1100');
    await userEvent.type(dialog.getByLabelText('Напоминать каждые, мин'), '2');
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    expect(dialog.getByText('Для условий «выше» — не выше порога')).toBeInTheDocument();
    expect(dialog.getByText('0 (не напоминать) или не меньше 5 мин')).toBeInTheDocument();
    expect(api.calls(`POST ${RULES}`)).toHaveLength(0);
  });

  it('429 quota-exceeded — предел правил на устройство по полю quota, окно остаётся открытым', async () => {
    const api = rulesApi();
    api.on(`POST ${RULES}`, () =>
      problem(429, 'quota-exceeded', {
        detail: 'Достигнут предел тарифа: правил на устройство — 10 из 10.',
        quota: { resource: 'rules', current: 10, limit: 10 },
      }),
    );
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: 'Добавить правило' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Сохранить' }));

    const alert = await within(screen.getByRole('dialog')).findByRole('alert');
    expect(alert).toHaveTextContent('Правило не создано');
    expect(alert).toHaveTextContent('Достигнут предел тарифа: правил на устройство — 10 из 10.');
  });

  it('422 — нарушение под полем формы', async () => {
    const api = rulesApi();
    api.on(`POST ${RULES}`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/hysteresisValue', detail: 'для операторов gt и gte гистерезис не выше порога' }],
      }),
    );
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: 'Добавить правило' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('для операторов gt и gte гистерезис не выше порога')).toBeInTheDocument();
    expect(within(screen.getByRole('dialog')).queryByRole('alert')).not.toBeInTheDocument();
  });

  it('изменение: If-Match из ETag карточки, в теле только изменённые поля, очищенное — null', async () => {
    const api = rulesApi();
    api.on(`GET ${RULE}`, () => json(200, co2, { ETag: '"v1"' }));
    api.on(`PATCH ${RULE}`, () => json(200, { ...co2, value: 1200, hysteresisValue: null }, { ETag: '"v2"' }));
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: /^Изменить правило CO₂ > 1\s000 ppm$/ }));
    const dialog = within(screen.getByRole('dialog', { name: 'Изменение правила' }));
    const value = await dialog.findByLabelText('Порог');
    expect(value).toHaveValue('1000');
    // Показатель правила не изменяется.
    expect(dialog.getByLabelText('Показатель')).toBeDisabled();
    expect(dialog.getByLabelText('Правило включено')).toBeChecked();

    await userEvent.clear(value);
    await userEvent.type(value, '1200');
    await userEvent.clear(dialog.getByLabelText('Значение возврата (гистерезис)'));
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    const [patch] = api.calls(`PATCH ${RULE}`);
    expect(patch?.headers.get('If-Match')).toBe('"v1"');
    expect(patch?.body).toEqual({ value: 1200, hysteresisValue: null });
  });

  it('ничего не изменено — окно закрывается без запроса', async () => {
    const api = rulesApi();
    api.on(`GET ${RULE}`, () => json(200, co2, { ETag: '"v1"' }));
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: /^Изменить правило CO₂ > 1\s000 ppm$/ }));
    await userEvent.click(await within(screen.getByRole('dialog')).findByRole('button', { name: 'Сохранить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    expect(api.calls(`PATCH ${RULE}`)).toHaveLength(0);
  });

  it('412 — перечитывает правило, показывает чужие изменения, повтор идёт с новым ETag', async () => {
    const api = rulesApi();
    let version = 1;
    api.on(`GET ${RULE}`, () =>
      version === 1 ? json(200, co2, { ETag: '"v1"' }) : json(200, { ...co2, value: 1100, severity: 'critical' }, { ETag: '"v2"' }),
    );
    api.on(`PATCH ${RULE}`, (request) => {
      if (request.headers.get('If-Match') === '"v1"') {
        version = 2;
        return problem(412, 'precondition-failed', {
          detail: 'Ресурс изменён другим запросом: перечитайте его и повторите изменение.',
        });
      }
      return json(200, { ...co2, value: 1100, severity: 'critical', enabled: false }, { ETag: '"v3"' });
    });
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: /^Изменить правило CO₂ > 1\s000 ppm$/ }));
    const dialog = within(screen.getByRole('dialog'));
    await userEvent.click(await dialog.findByLabelText('Правило включено'));
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    const alert = await dialog.findByRole('alert');
    expect(alert).toHaveTextContent('Правило изменили, пока вы его редактировали');
    expect(alert).toHaveTextContent('условие: CO₂ > 1 000 ppm → CO₂ > 1 100 ppm');
    expect(alert).toHaveTextContent('критичность: Предупреждение → Критично');
    // Форма заполнена текущей версией; правка пользователя (выключение)
    // сбросилась вместе с формой — её нужно повторить.
    expect(dialog.getByLabelText('Порог')).toHaveValue('1100');
    expect(dialog.getByLabelText('Правило включено')).toBeChecked();

    await userEvent.click(dialog.getByLabelText('Правило включено'));
    await userEvent.click(dialog.getByRole('button', { name: 'Сохранить' }));

    await vi.waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    expect(api.calls(`PATCH ${RULE}`).map((c) => [c.headers.get('If-Match'), c.body])).toEqual([
      ['"v1"', { enabled: false }],
      ['"v2"', { enabled: false }],
    ]);
  });

  it('удаляет правило после подтверждения', async () => {
    const api = rulesApi();
    api.on(`DELETE ${RULE}`, () => noContent());
    renderAt('/rules');

    await userEvent.click(await screen.findByRole('button', { name: /^Удалить правило CO₂ > 1\s000 ppm$/ }));
    const dialog = within(screen.getByRole('dialog', { name: 'Удаление правила' }));
    expect(dialog.getByText(/открытые тревоги правила закроются/)).toBeInTheDocument();
    api.on(`GET ${RULES}`, () => json(200, { items: [humidity], nextCursor: null }));
    await userEvent.click(dialog.getByRole('button', { name: 'Удалить' }));

    await vi.waitFor(() => {
      expect(screen.queryByText('CO₂ > 1 000 ppm')).not.toBeInTheDocument();
    });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.calls(`DELETE ${RULE}`)[0]?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it.each<[Schema<'Role'>]>([['operator'], ['viewer']])('%s: правила без кнопок изменения', async (role) => {
    rulesApi(member(role));
    renderAt('/rules');

    expect(await screen.findByText('CO₂ > 1 000 ppm')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Добавить правило' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Изменить правило/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Удалить правило/ })).not.toBeInTheDocument();
  });

  it('US-208: администратор на корпусе А и наблюдатель на Б — правила меняет только на А', async () => {
    const api = rulesApi(
      siteMember([
        { siteId: SITE_A, siteName: 'Корпус А', role: 'admin' },
        { siteId: SITE_B, siteName: 'Корпус Б', role: 'viewer' },
      ]),
      [
        { ...co2, effectiveSiteId: SITE_A },
        { ...humidity, effectiveSiteId: SITE_B },
      ],
      [
        { ...devices[0]!, siteId: SITE_A },
        { ...devices[1]!, siteId: SITE_B },
      ],
    );
    api.on(`DELETE ${RULE}`, () => noContent());
    renderAt('/rules');

    expect(await screen.findByText('Влажность < 30 %')).toBeInTheDocument();
    expect(within(ruleRow('Влажность < 30 %')).queryByRole('button')).not.toBeInTheDocument();
    // Новое правило — только для устройств корпуса А.
    await userEvent.click(screen.getByRole('button', { name: 'Добавить правило' }));
    const form = within(screen.getByRole('dialog', { name: 'Новое правило' }));
    expect(form.getAllByRole('option', { name: /Переговорная|ALV-0002/ }).map((o) => o.textContent)).toEqual([
      'Переговорная',
    ]);
    await userEvent.click(form.getByRole('button', { name: 'Отмена' }));

    await userEvent.click(screen.getByRole('button', { name: /^Удалить правило CO₂ > 1\s000 ppm$/ }));
    const confirm = within(screen.getByRole('dialog', { name: 'Удаление правила' }));
    await userEvent.click(confirm.getByRole('button', { name: 'Удалить' }));
    await vi.waitFor(() => {
      expect(api.calls(`DELETE ${RULE}`)).toHaveLength(1);
    });
  });
});
