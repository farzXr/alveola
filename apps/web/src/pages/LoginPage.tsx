// Вход (US-103, FR-2). Пароль приложение не получает и не видит: кнопка
// «Войти» — обычная ссылка на GET /api/v1/auth/login, сервер (BFF)
// перенаправляет на страницу входа Keycloak, обменивает код на токен
// внутри периметра, ставит куку сессии __Host-sid и возвращает на
// returnTo — адрес, с которого RequireAuth привёл на вход.
import { Alert, Anchor, Button, Divider, Text } from '@mantine/core';
import { Link, Navigate, useLocation } from 'react-router';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { PATHS, type LoginState } from '../paths.ts';
import { loginUrl, useSession } from '../session.ts';

/** Начало адреса приёма приглашения (PATHS.invitation без параметра). */
const INVITATION_PREFIX = PATHS.invitation.replace(':token', '');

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

  // Пришли по ссылке приглашения (R0.9.6): регистрировать свою
  // организацию приглашённому незачем — учётная запись создаётся на
  // странице входа, и после неё он возвращается к приглашению.
  const invited = from?.startsWith(INVITATION_PREFIX) ?? false;

  return (
    <AuthLayout title="Вход">
      {invited && (
        <Alert color="blue" title="Вас пригласили в организацию">
          Войдите, чтобы принять приглашение. Если учётной записи ещё нет, выберите «Регистрация» на странице входа и
          укажите адрес, на который пришло письмо.
        </Alert>
      )}
      <Text>
        Войдите учётной записью Alveola. Пароль вводится на странице входа платформы, а не в этом приложении.
      </Text>
      <Button component="a" href={loginUrl(from)} fullWidth>
        Войти
      </Button>
      <Anchor component={Link} to={PATHS.passwordReset} size="sm">
        Забыли пароль?
      </Anchor>
      <Anchor component={Link} to={PATHS.status} size="sm">
        Состояние платформы
      </Anchor>
      {!invited && <RegisterHint />}
    </AuthLayout>
  );
}

/** Путь к регистрации организации — для тех, у кого учётной записи нет. */
function RegisterHint() {
  return (
    <>
      <Divider label="Нет учётной записи?" labelPosition="center" />
      <Text size="sm" c="dimmed">
        На странице входа выберите «Регистрация» и создайте учётную запись, затем укажите название организации.
      </Text>
      <Button component="a" href={loginUrl(PATHS.register)} variant="light" fullWidth>
        Зарегистрировать организацию
      </Button>
    </>
  );
}
