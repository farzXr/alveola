// Восстановление доступа (US-104, FR-6). Пароль меняется на странице
// Keycloak по ссылке из письма; приложение только запрашивает письмо
// (POST /auth/password-reset).
//
// Ответ сервера одинаков для существующего и несуществующего адреса
// (202), и экран обязан показывать одинаковый текст: иначе форма стала бы
// средством проверки, зарегистрирован ли адрес. Отличается только ответ на
// адрес неверного формата (422) — он не зависит от учётных записей.
import { Anchor, Button, Text, TextInput } from '@mantine/core';
import { fieldErrors, unwrap } from '@alveola/api-client';
import { useMutation } from '@tanstack/react-query';
import { useState, type SubmitEvent } from 'react';
import { Link } from 'react-router';
import { api } from '../api.ts';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { PATHS } from '../paths.ts';

export function PasswordResetPage() {
  const [email, setEmail] = useState('');
  const [missing, setMissing] = useState(false);
  const reset = useMutation({
    mutationFn: (address: string) => unwrap(api.POST('/auth/password-reset', { body: { email: address } })),
  });

  const backToLogin = (
    <Anchor component={Link} to={PATHS.login} size="sm">
      Вернуться ко входу
    </Anchor>
  );

  if (reset.isSuccess) {
    return (
      <AuthLayout title="Проверьте почту">
        <Text>
          Если адрес {reset.variables} зарегистрирован, на него отправлено письмо со ссылкой для смены пароля.
          Ссылка действует ограниченное время. Если письма нет, проверьте папку «Спам».
        </Text>
        {backToLogin}
      </AuthLayout>
    );
  }

  const fields = fieldErrors(reset.error);
  const onSubmit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const address = email.trim();
    setMissing(address === '');
    if (address !== '') reset.mutate(address);
  };

  return (
    <AuthLayout title="Восстановление доступа">
      <Text size="sm">Укажите адрес, на который зарегистрирована учётная запись. Мы отправим ссылку для смены пароля.</Text>
      {/* noValidate: формат адреса проверяет сервер (422), и сообщение
          одно и то же во всех браузерах. */}
      <form onSubmit={onSubmit} noValidate>
        <TextInput
          label="Электронная почта"
          type="email"
          autoComplete="email"
          value={email}
          onChange={(event) => {
            setEmail(event.currentTarget.value);
          }}
          error={missing ? 'Укажите адрес' : fields.email}
          mb="md"
        />
        <Button type="submit" loading={reset.isPending} fullWidth>
          Отправить ссылку
        </Button>
      </form>
      {reset.isError && fields.email === undefined && <ErrorAlert error={reset.error} title="Запрос не отправлен" />}
      {backToLogin}
    </AuthLayout>
  );
}
