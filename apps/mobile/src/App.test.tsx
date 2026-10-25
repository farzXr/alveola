import { fireEvent, screen, waitFor } from '@testing-library/react-native';
import { SESSION_EXPIRED } from './auth/manager.ts';
import { REFRESH_TOKEN_KEY } from './auth/oidc.ts';
import { json, problem } from './test/api.ts';
import { fakeBackend } from './test/auth.ts';
import { ALERT, orgRoutes } from './test/fixtures.ts';
import { USER, renderApp } from './test/render.tsx';

describe('вход', () => {
  it('без сохранённого сеанса — экран входа; «Войти» → браузер → показания организации', async () => {
    const { backend, storage } = await renderApp(orgRoutes());
    await fireEvent.press(await screen.findByText('Войти'));
    expect(await screen.findByText('Переговорная')).toBeOnTheScreen();
    expect(backend.authorize).toHaveBeenCalledTimes(1);
    expect(storage.data.get(REFRESH_TOKEN_KEY)).toBe('refresh-1');
  });

  it('корпоративный вход передаёт код организации подсказкой провайдера', async () => {
    const { backend } = await renderApp(orgRoutes());
    await fireEvent.press(await screen.findByText('Корпоративный вход'));
    await fireEvent.changeText(screen.getByLabelText('Код входа организации'), ' sso-org1 ');
    await fireEvent.press(screen.getByText('Войти через организацию'));
    await screen.findByText('Переговорная');
    expect(backend.authorize).toHaveBeenCalledWith(
      expect.objectContaining({ extraParams: { kc_idp_hint: 'sso-org1' } }),
      expect.anything(),
    );
  });

  it('сохранённый сеанс восстанавливается без экрана входа', async () => {
    const { backend } = await renderApp(orgRoutes(), { signedIn: true });
    expect(await screen.findByText('Переговорная')).toBeOnTheScreen();
    expect(backend.authorize).not.toHaveBeenCalled();
    expect(backend.refresh).toHaveBeenCalledTimes(1);
  });

  it('401 сервера — экран входа с сообщением о завершённом сеансе', async () => {
    await renderApp({ ...orgRoutes(), 'GET /me': () => problem(401, 'unauthorized') }, { signedIn: true });
    expect(await screen.findByText(SESSION_EXPIRED)).toBeOnTheScreen();
  });

  it('пользователь без организации — подсказка о веб-клиенте', async () => {
    await renderApp({ 'GET /me': () => json(200, { userId: 'u2', email: 'new@example.ru' }) }, { signedIn: true });
    expect(await screen.findByText(/не состоит в организации/)).toBeOnTheScreen();
  });

  it('выход завершает сеанс Keycloak и возвращает экран входа', async () => {
    const backend = fakeBackend();
    const { storage } = await renderApp(orgRoutes(), { signedIn: true, backend });
    await screen.findByText('Переговорная');
    await fireEvent.press(screen.getByText('Профиль'));
    expect(await screen.findByText(USER.displayName)).toBeOnTheScreen();
    await fireEvent.press(screen.getByText('Выйти'));
    expect(await screen.findByText('Войти')).toBeOnTheScreen();
    await waitFor(() => {
      expect(backend.openAuthSession).toHaveBeenCalledTimes(1);
    });
    expect(storage.data.size).toBe(0);
  });
});

describe('показания и история', () => {
  it('карточка устройства: индекс с категорией, значения, тревоги', async () => {
    await renderApp(orgRoutes(), { signedIn: true });
    expect(await screen.findByText('Индекс 112')).toBeOnTheScreen();
    expect(screen.getByText('Вредно для чувствительных групп')).toBeOnTheScreen();
    expect(screen.getByText('CO₂ 1 210 ppm · 23,4 °C · 44 %')).toBeOnTheScreen();
    expect(screen.getByText('Открытых тревог: 1')).toBeOnTheScreen();
    expect(screen.getByText('В сети')).toBeOnTheScreen();
  });

  it('нажатие на устройство — история за сутки по часам; «Назад» — к показаниям', async () => {
    const { server } = await renderApp(
      orgRoutes({
        'GET /organizations/org1/devices/d1/telemetry/history': () =>
          json(200, {
            deviceId: 'd1',
            resolution: 'hour',
            aqiFormulaVersions: [1],
            points: [
              {
                timestamp: '2026-10-25T09:00:00Z',
                samples: 120,
                aqiFormulaVersion: 1,
                co2Ppm: { avg: 900, max: 1210 },
                temperatureC: { avg: 22.5, max: 23 },
                humidityPct: { avg: 44, max: 45 },
                aqi: { avg: 60, max: 112 },
              },
            ],
          }),
      }),
      { signedIn: true },
    );
    await fireEvent.press(await screen.findByLabelText('Переговорная'));
    expect(await screen.findByText('09:00')).toBeOnTheScreen();
    expect(screen.getByText('CO₂ 900 ppm · 22,5 °C · 44 %')).toBeOnTheScreen();
    expect(screen.getByLabelText('Индекс до 112: Вредно для чувствительных групп')).toBeOnTheScreen();
    expect(server.calls('GET /organizations/org1/devices/d1/telemetry/history')[0]!.query.get('resolution')).toBe('hour');
    await fireEvent.press(screen.getByText('‹ Назад'));
    expect(await screen.findByText('Индекс 112')).toBeOnTheScreen();
  });

  it('отказ сети — сообщение и «Повторить»', async () => {
    let fail = true;
    await renderApp(
      orgRoutes({
        'GET /organizations/org1/telemetry/latest': () => {
          if (fail) return Promise.reject(new TypeError('Network request failed'));
          return json(200, { items: [] });
        },
      }),
      { signedIn: true },
    );
    expect(await screen.findByText('Нет связи с сервером. Проверьте подключение и повторите.')).toBeOnTheScreen();
    fail = false;
    await fireEvent.press(screen.getByText('Повторить'));
    expect(await screen.findByText('Переговорная')).toBeOnTheScreen();
  });
});

describe('тревоги', () => {
  it('открытые тревоги → карточка → подтверждение', async () => {
    const { server } = await renderApp(
      orgRoutes({
        'POST /organizations/org1/alerts/a1/ack': () =>
          json(200, { ...ALERT, state: 'acknowledged', acknowledgedAt: '2026-10-25T10:01:00Z' }),
      }),
      { signedIn: true },
    );
    await screen.findByText('Переговорная');
    await fireEvent.press(screen.getByText('Тревоги'));
    expect(await screen.findByText('Переговорная · Критическая')).toBeOnTheScreen();
    await fireEvent.press(screen.getByLabelText('CO₂ 1 210 ppm, порог 1 200 ppm'));
    expect(await screen.findByText('Напоминаний отправлено: 1')).toBeOnTheScreen();
    await fireEvent.press(screen.getByText('Подтвердить'));
    expect(await screen.findByText('Подтверждена: 25.10, 10:01')).toBeOnTheScreen();
    expect(screen.queryByText('Подтвердить')).toBeNull();
    const [ack] = server.calls('POST /organizations/org1/alerts/a1/ack');
    expect(ack!.headers.get('Idempotency-Key')).toBe('idem-1');
    expect(ack!.headers.get('Authorization')).toBe('Bearer access-2');
  });

  it('наблюдатель без права подтверждения — понятный отказ', async () => {
    await renderApp(orgRoutes({ 'POST /organizations/org1/alerts/a1/ack': () => problem(403, 'forbidden') }), { signedIn: true });
    await screen.findByText('Переговорная');
    await fireEvent.press(screen.getByText('Тревоги'));
    await fireEvent.press(await screen.findByLabelText('CO₂ 1 210 ppm, порог 1 200 ppm'));
    await fireEvent.press(await screen.findByText('Подтвердить'));
    expect(await screen.findByText('Недостаточно прав для этого действия.')).toBeOnTheScreen();
  });

  it('закрытая тревога — 409 словами', async () => {
    await renderApp(orgRoutes({ 'POST /organizations/org1/alerts/a1/ack': () => problem(409, 'conflict') }), { signedIn: true });
    await screen.findByText('Переговорная');
    await fireEvent.press(screen.getByText('Тревоги'));
    await fireEvent.press(await screen.findByLabelText('CO₂ 1 210 ppm, порог 1 200 ppm'));
    await fireEvent.press(await screen.findByText('Подтвердить'));
    expect(await screen.findByText('Тревога уже закрыта.')).toBeOnTheScreen();
  });
});
