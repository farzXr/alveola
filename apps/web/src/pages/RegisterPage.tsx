// Регистрация организации (US-101, FR-1, FR-5).
//
// Путь пользователя: «Зарегистрировать организацию» на странице входа →
// создание учётной записи на странице Keycloak → возврат сюда уже с
// сессией, но без организации → эта форма → POST /organizations.
// Владелец — сам вошедший пользователь, и ownerEmail обязан совпадать с
// адресом его учётной записи (сервер проверяет, 422 /ownerEmail), поэтому
// поле не редактируется.
//
// Организация создаётся сразу (201, pendingVerification), а привязку
// учётной записи к ней и письмо подтверждения адреса выполняет Identity &
// Access асинхронно, по событию. Поэтому после ответа экран опрашивает
// GET /me, пока в нём не появится organizationId, и тогда переводит на
// дашборд; напоминание о подтверждении адреса показывает
// EmailVerificationBanner.
import { Alert, Button, Loader, Group, Text, TextInput } from '@mantine/core';
import { fieldErrors, unwrap, type Schema } from '@alveola/api-client';
import { useMutation } from '@tanstack/react-query';
import { useState, type SubmitEvent } from 'react';
import { Navigate } from 'react-router';
import { api } from '../api.ts';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { LogoutButton } from '../components/LogoutButton.tsx';
import { PATHS } from '../paths.ts';
import { useCurrentUser, useSession } from '../session.ts';

/**
 * Период опроса /me после регистрации. Привязка учётной записи к
 * организации — доставка события и вызов Keycloak, обычно секунды;
 * пользователь в это время смотрит на экран ожидания.
 */
const REGISTRATION_POLL_MS = 2_000;

/** Через сколько ожидания показать подсказку, что что-то идёт не так. */
const SLOW_REGISTRATION_MS = 30_000;

interface Created {
  organization: Schema<'Organization'>;
  /** Время ответа 201 — от него отсчитывается долгое ожидание. */
  at: number;
}

export function RegisterPage() {
  const user = useCurrentUser();
  const [created, setCreated] = useState<Created | null>(null);
  const [name, setName] = useState('');
  const [missing, setMissing] = useState(false);
  // Опрос включается только после регистрации: форма сама по себе
  // ничего от сервера не ждёт.
  const session = useSession(created ? REGISTRATION_POLL_MS : false);

  const create = useMutation({
    // plan передаётся явно: у поля в контракте есть default, и
    // openapi-typescript делает такое поле обязательным в типе
    // (defaultNonNullable). Сервер принимает только trial (422 /plan).
    mutationFn: (orgName: string) =>
      unwrap(api.POST('/organizations', { body: { name: orgName, ownerEmail: user.email, plan: 'trial' } })),
    onSuccess: (organization) => {
      setCreated({ organization, at: Date.now() });
    },
  });

  // Организация появилась (или уже была — пользователь открыл адрес
  // регистрации, состоя в организации): дальше — приложение.
  if (user.organizationId !== undefined) {
    return <Navigate to={PATHS.dashboard} replace />;
  }

  if (created) {
    // dataUpdatedAt обновляется с каждым ответом опроса: по нему, а не по
    // Date.now() при отрисовке, видно, сколько длится ожидание.
    const slow = session.dataUpdatedAt - created.at > SLOW_REGISTRATION_MS;
    return (
      <AuthLayout title="Организация зарегистрирована">
        <Text>
          Организация «{created.organization.name}» создана. Письмо со ссылкой для подтверждения адреса отправлено
          на {user.email} — перейдите по ней, чтобы начать пробный период.
        </Text>
        <Group gap="sm">
          <Loader size="sm" aria-label="Ожидание организации" />
          <Text size="sm">Подключаем учётную запись к организации…</Text>
        </Group>
        {slow && (
          <Alert color="yellow">
            Подключение занимает больше обычного. Страница продолжает проверять сама; если за несколько минут
            ничего не изменится, выйдите и войдите снова.
          </Alert>
        )}
        {session.isError && <ErrorAlert error={session.error} title="Не удалось проверить состояние" />}
      </AuthLayout>
    );
  }

  const fields = fieldErrors(create.error);
  const formError = create.isError && fields.name === undefined && fields.ownerEmail === undefined;
  const onSubmit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const orgName = name.trim();
    setMissing(orgName === '');
    if (orgName !== '') create.mutate(orgName);
  };

  return (
    <AuthLayout title="Регистрация организации">
      <Text size="sm">
        Учётная запись {user.email} пока не состоит ни в одной организации. Зарегистрируйте свою — вы станете её
        владельцем, тариф — пробный. Если вас пригласили в существующую организацию, откройте ссылку из письма-приглашения.
      </Text>
      <form onSubmit={onSubmit} noValidate>
        <TextInput
          label="Название организации"
          value={name}
          onChange={(event) => {
            setName(event.currentTarget.value);
          }}
          error={missing ? 'Укажите название' : fields.name}
          mb="sm"
        />
        <TextInput
          label="Адрес владельца"
          description="Адрес вашей учётной записи: на него придёт письмо для подтверждения"
          value={user.email}
          readOnly
          error={fields.ownerEmail}
          mb="md"
        />
        <Button type="submit" loading={create.isPending} fullWidth>
          Зарегистрировать
        </Button>
      </form>
      {formError && <ErrorAlert error={create.error} title="Организация не зарегистрирована" />}
      <Group justify="flex-end">
        <LogoutButton />
      </Group>
    </AuthLayout>
  );
}
