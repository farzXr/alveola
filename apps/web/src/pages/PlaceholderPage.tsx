// Заглушка раздела, экран которого появляется в следующей задаче этапа.
import { Text, Title } from '@mantine/core';

export function PlaceholderPage({ title }: { title: string }) {
  return (
    <>
      <Title order={2} mb="sm">
        {title}
      </Title>
      <Text c="dimmed">Раздел в разработке.</Text>
    </>
  );
}
