import { fireEvent, screen, waitFor } from '@testing-library/react-native';
import { PUSH_DEVICE_KEY, saveDevice } from '../push/registration.ts';
import { json, problem } from '../test/api.ts';
import { fakeBackend } from '../test/auth.ts';
import { orgRoutes } from '../test/fixtures.ts';
import { fakePushService } from '../test/push.ts';
import { USER, renderApp } from '../test/render.tsx';

async function openProfile() {
  await screen.findByText('Переговорная');
  await fireEvent.press(screen.getByText('Профиль'));
  await screen.findByText(USER.displayName);
}

describe('удаление профиля из приложения (R2.7.4, требование Google Play)', () => {
  it('подтверждение → DELETE /me → запись телефона и сеанс стёрты, экран входа', async () => {
    const backend = fakeBackend();
    const push = fakePushService();
    await saveDevice(push.storage, { orgId: 'org1', channelId: 'ch-rs', provider: 'rustore', token: 't', consentVersion: 'v' });
    const { server, storage } = await renderApp(
      orgRoutes({ 'DELETE /me': () => json(202, { requestId: 'r1', type: 'deletion', status: 'pending' }) }),
      { signedIn: true, backend, push },
    );
    await openProfile();

    await fireEvent.press(screen.getByText('Удалить профиль'));
    expect(screen.getByText(/Отменить удаление нельзя/)).toBeOnTheScreen();
    expect(server.calls('DELETE /me')).toHaveLength(0);
    await fireEvent.press(screen.getAllByText('Удалить профиль').at(-1)!);

    expect(await screen.findByText('Войти')).toBeOnTheScreen();
    expect(server.calls('DELETE /me')).toHaveLength(1);
    expect(push.storage.data.has(PUSH_DEVICE_KEY)).toBe(false);
    await waitFor(() => {
      expect(storage.data.size).toBe(0);
    });
  });

  it('отмена — запроса нет', async () => {
    const { server } = await renderApp(orgRoutes(), { signedIn: true });
    await openProfile();
    await fireEvent.press(screen.getByText('Удалить профиль'));
    await fireEvent.press(screen.getByText('Отмена'));
    expect(server.calls('DELETE /me')).toHaveLength(0);
    expect(screen.getByText(USER.displayName)).toBeOnTheScreen();
  });

  it('единственный владелец — пояснение сервера, сеанс сохраняется (FR-50)', async () => {
    await renderApp(
      orgRoutes({
        'DELETE /me': () =>
          problem(409, 'conflict', { detail: 'Вы единственный владелец организации: передайте права владельца другому участнику.' }),
      }),
      { signedIn: true },
    );
    await openProfile();
    await fireEvent.press(screen.getByText('Удалить профиль'));
    await fireEvent.press(screen.getAllByText('Удалить профиль').at(-1)!);
    expect(await screen.findByText(/единственный владелец организации/)).toBeOnTheScreen();
    expect(screen.getByText(USER.displayName)).toBeOnTheScreen();
  });
});
