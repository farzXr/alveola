// Макет экранов вне приложения: вход, регистрация организации,
// восстановление доступа — карточка по центру без навигации.
import { Center, Paper, Stack, Title } from '@mantine/core';
import type { ReactNode } from 'react';

export function AuthLayout({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Center mih="100vh" p="md">
      <Paper withBorder p="xl" maw={460} w="100%">
        <Title order={2} mb="md">
          {title}
        </Title>
        <Stack gap="md">{children}</Stack>
      </Paper>
    </Center>
  );
}
