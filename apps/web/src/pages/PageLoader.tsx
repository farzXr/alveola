// Ожидание кода лениво загружаемого экрана.
import { Center, Loader } from '@mantine/core';

export function PageLoader() {
  return (
    <Center p="xl">
      <Loader aria-label="Загрузка страницы" />
    </Center>
  );
}
