// Заглушка страницы входа. Вход через BFF (GET /auth/login), выход,
// регистрация и восстановление доступа — R0.9.2.
import { Center, Paper, Text, Title } from '@mantine/core';

export function LoginPage() {
  return (
    <Center h="100vh" p="md">
      <Paper withBorder p="xl" maw={420} w="100%">
        <Title order={2} mb="sm">
          Вход
        </Title>
        <Text c="dimmed">Сессия не найдена или истекла.</Text>
      </Paper>
    </Center>
  );
}
