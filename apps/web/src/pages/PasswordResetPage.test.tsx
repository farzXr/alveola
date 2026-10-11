import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mockApi, noContent, problem } from '../test/api.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const sameAnswer = 'Если адрес anyone@example.com зарегистрирован, на него отправлено письмо со ссылкой для смены пароля.';

describe('PasswordResetPage', () => {
  it('отправляет адрес и показывает ответ, не зависящий от существования учётной записи', async () => {
    const api = mockApi({ 'POST /auth/password-reset': () => noContent(202) });
    renderAt('/password-reset');

    await userEvent.type(screen.getByLabelText('Электронная почта'), '  anyone@example.com ');
    await userEvent.click(screen.getByRole('button', { name: 'Отправить ссылку' }));

    expect(await screen.findByRole('heading', { name: 'Проверьте почту' })).toBeInTheDocument();
    expect(screen.getByText(sameAnswer, { exact: false })).toBeInTheDocument();
    const [call] = api.calls('POST /auth/password-reset');
    expect(call?.body).toEqual({ email: 'anyone@example.com' });
    // Без сессии GET /me не нужен: экран открыт для всех.
    expect(api.calls('GET /me')).toHaveLength(0);
    expect(api.unhandled).toEqual([]);
  });

  it('показывает ошибку формата адреса (422) под полем', async () => {
    mockApi({
      'POST /auth/password-reset': () =>
        problem(422, 'validation-failed', {
          detail: 'Запрос содержит недопустимые значения.',
          errors: [{ pointer: '/email', detail: 'неверный адрес электронной почты', code: 'invalid-format' }],
        }),
    });
    renderAt('/password-reset');

    await userEvent.type(screen.getByLabelText('Электронная почта'), 'not-an-address');
    await userEvent.click(screen.getByRole('button', { name: 'Отправить ссылку' }));

    expect(await screen.findByText('неверный адрес электронной почты')).toBeInTheDocument();
    expect(screen.getByLabelText('Электронная почта')).toHaveAttribute('aria-invalid', 'true');
    expect(screen.queryByRole('heading', { name: 'Проверьте почту' })).not.toBeInTheDocument();
    // Ошибка поля не дублируется общим сообщением.
    expect(screen.queryByText('Запрос не отправлен')).not.toBeInTheDocument();
  });

  it('показывает пояснение сервера при превышении частоты (429)', async () => {
    mockApi({
      'POST /auth/password-reset': () =>
        problem(429, 'rate-limited', { title: 'Слишком много запросов', detail: 'Повторите запрос позже.' }),
    });
    renderAt('/password-reset');

    await userEvent.type(screen.getByLabelText('Электронная почта'), 'anyone@example.com');
    await userEvent.click(screen.getByRole('button', { name: 'Отправить ссылку' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Повторите запрос позже.');
  });

  it('не отправляет пустой адрес', async () => {
    const api = mockApi();
    renderAt('/password-reset');

    await userEvent.click(screen.getByRole('button', { name: 'Отправить ссылку' }));

    expect(screen.getByText('Укажите адрес')).toBeInTheDocument();
    expect(api.requests).toHaveLength(0);
  });
});
