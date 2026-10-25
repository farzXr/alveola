// Вход (US-103, FR-2). Пароль приложение не получает и не видит: кнопка
// «Войти» — обычная ссылка на GET /api/v1/auth/login, сервер (BFF)
// перенаправляет на страницу входа Keycloak, обменивает код на токен
// внутри периметра, ставит куку сессии __Host-sid и возвращает на
// returnTo — адрес, с которого RequireAuth привёл на вход.
//
// Вход через корпоративный SSO (US-102, FR-3; R1.8.3): ссылка организации
// (/login?sso=<idpAlias>, loginUrl настроек федерации) показывает кнопку
// «Войти через SSO» и запоминает провайдера в браузере; без ссылки
// «Войти через SSO» открывает поле, куда вставляется ссылка или
// псевдоним (sso.ts — почему не домен адреса). Отказ сервера во входе
// через SSO возвращает сюда с ?error=sso_unavailable|sso_denied.
import { Alert, Anchor, Button, Divider, Stack, Text, TextInput } from '@mantine/core';
import { useState } from 'react';
import { Link, Navigate, useLocation, useSearchParams } from 'react-router';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { PATHS, type LoginState } from '../paths.ts';
import { loginUrl, useSession } from '../session.ts';
import { SSO_ERRORS, parseSsoAlias, rememberSsoAlias, rememberedSsoAlias } from '../sso.ts';

/** Начало адреса приёма приглашения (PATHS.invitation без параметра). */
const INVITATION_PREFIX = PATHS.invitation.replace(':token', '');

function returnPath(state: unknown): string | undefined {
  const from = (state as Partial<LoginState> | null)?.from;
  return typeof from === 'string' ? from : undefined;
}

export function LoginPage() {
  const location = useLocation();
  const from = returnPath(location.state);
  const [params] = useSearchParams();
  // Провайдер организации: из ссылки входа (запоминается), иначе —
  // запомненный при прошлом входе по ссылке.
  const [ssoAlias, setSsoAlias] = useState<string | undefined>(() => {
    const linked = parseSsoAlias(params.get('sso') ?? '');
    if (linked !== undefined) rememberSsoAlias(linked);
    return linked ?? rememberedSsoAlias();
  });
  const ssoError = SSO_ERRORS[params.get('error') ?? ''];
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
      {ssoError && (
        <Alert color="red" title={ssoError.title} role="alert">
          {ssoError.text}
        </Alert>
      )}
      <Text>
        Войдите учётной записью Alveola. Пароль вводится на странице входа платформы, а не в этом приложении.
      </Text>
      <Button component="a" href={loginUrl(from)} fullWidth variant={ssoAlias ? 'default' : 'filled'}>
        Войти
      </Button>
      <SsoLogin
        alias={ssoAlias}
        from={from}
        onChange={(alias) => {
          rememberSsoAlias(alias);
          setSsoAlias(alias);
        }}
      />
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

/**
 * «Войти через SSO» (US-102): с известным провайдером организации —
 * ссылка на вход через него; без него — поле для ссылки входа, которую
 * выдал администратор организации.
 */
function SsoLogin({
  alias,
  from,
  onChange,
}: {
  alias: string | undefined;
  from: string | undefined;
  onChange: (alias: string | undefined) => void;
}) {
  const [open, setOpen] = useState(false);
  const [input, setInput] = useState('');
  if (alias !== undefined) {
    return (
      <Stack gap={4}>
        <Button component="a" href={loginUrl(from, alias)} fullWidth>
          Войти через SSO
        </Button>
        <Anchor
          component="button"
          type="button"
          size="sm"
          onClick={() => {
            onChange(undefined);
          }}
        >
          Это не моя организация
        </Anchor>
      </Stack>
    );
  }
  if (!open) {
    return (
      <Button
        variant="light"
        fullWidth
        onClick={() => {
          setOpen(true);
        }}
      >
        Войти через SSO
      </Button>
    );
  }
  const parsed = parseSsoAlias(input);
  return (
    <Stack gap="xs">
      <TextInput
        label="Ссылка для входа через SSO"
        description="Её выдаёт администратор вашей организации: вставьте ссылку целиком."
        value={input}
        error={input !== '' && parsed === undefined ? 'Это не ссылка для входа через SSO' : undefined}
        onChange={(e) => {
          setInput(e.currentTarget.value);
        }}
      />
      <Button
        disabled={parsed === undefined}
        onClick={() => {
          onChange(parsed);
        }}
      >
        Продолжить
      </Button>
    </Stack>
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
