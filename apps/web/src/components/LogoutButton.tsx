// Кнопка выхода в шапке приложения (US-103).
import { Button, Group, Text } from '@mantine/core';
import { errorMessage } from '../errors.ts';
import { useLogout } from '../session.ts';

export function LogoutButton() {
  const logout = useLogout();
  return (
    <Group gap="xs" wrap="nowrap">
      {logout.isError && (
        <Text size="xs" c="red" role="alert">
          {errorMessage(logout.error)}
        </Text>
      )}
      <Button
        variant="subtle"
        size="xs"
        loading={logout.isPending}
        onClick={() => {
          logout.mutate();
        }}
      >
        Выйти
      </Button>
    </Group>
  );
}
