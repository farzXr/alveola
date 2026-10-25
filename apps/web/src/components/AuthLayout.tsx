// Макет экранов вне приложения: вход, регистрация организации,
// восстановление доступа — карточка по центру без навигации. Под
// карточкой — ссылка на политику обработки персональных данных (R1.8.6):
// на этих экранах пользователь начинает регистрацию и вход.
import { Center, Paper, Stack, Title } from '@mantine/core';
import type { ReactNode } from 'react';
import { PrivacyPolicyLink } from './PrivacyPolicyLink.tsx';

export function AuthLayout({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Center mih="100vh" p="md">
      <Stack gap="xs" align="center" maw={460} w="100%">
        <Paper withBorder p="xl" w="100%">
          <Title order={2} mb="md">
            {title}
          </Title>
          <Stack gap="md">{children}</Stack>
        </Paper>
        <PrivacyPolicyLink />
      </Stack>
    </Center>
  );
}
