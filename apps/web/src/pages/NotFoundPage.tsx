import { Anchor, Text, Title } from '@mantine/core';
import { Link } from 'react-router';
import { PATHS } from '../paths.ts';

export function NotFoundPage() {
  return (
    <>
      <Title order={2} mb="sm">
        Страница не найдена
      </Title>
      <Text>
        <Anchor component={Link} to={PATHS.dashboard}>
          Перейти на дашборд
        </Anchor>
      </Text>
    </>
  );
}
