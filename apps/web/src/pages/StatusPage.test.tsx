import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { PlatformStatus } from '../platformStatus.ts';
import { json, mockApi, problem } from '../test/api.ts';
import { owner } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const degraded: PlatformStatus = {
  state: 'degraded',
  availability30d: 0.99954,
  maintenanceWindow: {
    from: '2026-10-20T23:00:00Z',
    to: '2026-10-21T01:00:00Z',
    description: 'Обновление хранилища показаний.',
    criticalDeliveryPreserved: true,
  },
  incidents: [
    {
      id: 'b6c7a1d0-0000-4000-8000-000000000001',
      severity: 'sev2',
      startedAt: '2026-10-11T10:00:00Z',
      summary: 'Критические оповещения доставляются с задержкой.',
    },
    {
      id: 'b6c7a1d0-0000-4000-8000-000000000002',
      severity: 'sev1',
      startedAt: '2026-10-09T08:00:00Z',
      resolvedAt: '2026-10-09T08:40:00Z',
      summary: 'Платформа недоступна.',
    },
  ],
  dashboardUrl: 'https://grafana.example/d/alveola-modules',
};

describe('StatusPage', () => {
  it('без входа показывает состояние, доступность за 30 дней, окно обслуживания и инциденты (US-803)', async () => {
    const api = mockApi({ 'GET /status': () => json(200, degraded) });
    renderAt('/status');

    expect(await screen.findByLabelText('Состояние')).toHaveTextContent('Работает с деградацией');
    expect(screen.getByLabelText('Доступность за 30 дней')).toHaveTextContent('99,954 %');
    expect(screen.getByText(/Обновление хранилища показаний/)).toBeInTheDocument();
    expect(screen.getByText('Критические оповещения доставляются в течение всего окна.')).toBeInTheDocument();

    const openIncidents = screen.getByRole('heading', { name: 'Открытые инциденты' }).parentElement!;
    expect(within(openIncidents).getByText('Критические оповещения доставляются с задержкой.')).toBeInTheDocument();
    expect(within(openIncidents).getByText('Существенный')).toBeInTheDocument();
    expect(within(openIncidents).getByText(/продолжается/)).toBeInTheDocument();
    const resolved = screen.getByRole('heading', { name: 'Завершённые за неделю' }).parentElement!;
    expect(within(resolved).getByText('Платформа недоступна.')).toBeInTheDocument();
    expect(within(resolved).getByText(/завершён: 09\.10\.2026, 08:40:00/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Подробные показатели' })).toHaveAttribute(
      'href',
      'https://grafana.example/d/alveola-modules',
    );

    // Страница открыта без сессии: GET /me ей не нужен.
    expect(api.calls('GET /me')).toHaveLength(0);
    expect(api.unhandled).toEqual([]);
  });

  it('штатная работа без инцидентов и окна', async () => {
    mockApi({ 'GET /status': () => json(200, { state: 'operational', availability30d: 1, incidents: [] }) });
    renderAt('/status');

    expect(await screen.findByLabelText('Состояние')).toHaveTextContent('Работает штатно');
    expect(screen.getByLabelText('Доступность за 30 дней')).toHaveTextContent('100 %');
    expect(screen.getByText('Открытых инцидентов нет.')).toBeInTheDocument();
    expect(screen.queryByText('Плановое обслуживание')).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Завершённые за неделю' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Подробные показатели' })).not.toBeInTheDocument();
  });

  it('недоступность платформы и окно без гарантии доставки', async () => {
    mockApi({
      'GET /status': () =>
        json(200, {
          ...degraded,
          state: 'majorOutage',
          maintenanceWindow: { ...degraded.maintenanceWindow, criticalDeliveryPreserved: false },
        }),
    });
    renderAt('/status');

    expect(await screen.findByLabelText('Состояние')).toHaveTextContent('Недоступна');
    expect(screen.getByText('Во время окна доставка критических оповещений может задерживаться.')).toBeInTheDocument();
  });

  it('сводка недоступна (503) — сообщение об ошибке после повторов', async () => {
    const api = mockApi({ 'GET /status': () => problem(503, 'authz-unavailable', { detail: 'Повторите запрос позже.' }) });
    renderAt('/status');

    // Ответ 5xx клиент повторяет дважды с отсрочкой (createQueryClient).
    expect(await screen.findByRole('alert', {}, { timeout: 5000 })).toHaveTextContent('Повторите запрос позже.');
    expect(api.calls('GET /status')).toHaveLength(3);
  });

  it('ссылка в шапке приложения для вошедшего пользователя', async () => {
    mockApi({ 'GET /me': () => json(200, owner), 'GET /status': () => json(200, degraded) });
    renderAt('/settings/x');

    const header = await screen.findByRole('banner');
    await userEvent.click(within(header).getByRole('link', { name: 'Состояние' }));
    expect(await screen.findByRole('heading', { name: 'Состояние платформы Alveola' })).toBeInTheDocument();
  });

  it('ссылка со страницы входа', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized'), 'GET /status': () => json(200, degraded) });
    renderAt('/login');

    await userEvent.click(await screen.findByRole('link', { name: 'Состояние платформы' }));
    expect(await screen.findByRole('heading', { name: 'Состояние платформы Alveola' })).toBeInTheDocument();
  });
});
