// Вход (US-103, FR-2). Пароль приложение не получает и не видит: кнопка
// «Войти» — обычная ссылка на GET /api/v1/auth/login, сервер (BFF)
// перенаправляет на страницу входа Keycloak, обменивает код на токен
// внутри периметра, ставит куку сессии __Host-sid и возвращает на
// returnTo — адрес, с которого RequireAuth привёл на вход.
import { Anchor, Button, Divider, Text } from '@mantine/core';
import { Link, Navigate, useLocation } from 'react-router';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { PATHS, type LoginState } from '../paths.ts';
import { loginUrl, useSession } from '../session.ts';

function returnPath(state: unknown): string | undefined {
  const from = (state as Partial<LoginState> | null)?.from;
  return typeof from === 'string' ? from : undefined;
}

export function LoginPage() {
  const location = useLocation();
  const from = returnPath(location.state);
  // Сессия уже есть (открыли /login из закладки, вернулись «назад» после
  // входа) — входить повторно незачем.
  const session = useSession();
  if (session.data) {
    return <Navigate to={from ?? PATHS.dashboard} replace />;
  }

  return (
    <AuthLayout title="Вход">
      <Text>
        Войдите учётной записью Alveola. Пароль вводится на странице входа платформы, а не в этом приложении.
      </Text>
      <Button component="a" href={loginUrl(from)} fullWidth>
        Войти
      </Button>
      <Anchor component={Link} to={PATHS.passwordReset} size="sm">
        Забыли пароль?
      </Anchor>
      <Divider label="Нет учётной записи?" labelPosition="center" />
      <Text size="sm" c="dimmed">
        На странице входа выберите «Регистрация» и создайте учётную запись, затем укажите название организации.
      </Text>
      <Button component="a" href={loginUrl(PATHS.register)} variant="light" fullWidth>
        Зарегистрировать организацию
      </Button>
    </AuthLayout>
  );
}
