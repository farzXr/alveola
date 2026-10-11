// Значение индекса с цветом и подписью категории (06-data-contracts.md,
// раздел 5.3). Категорию текущего показания назвал сервер
// (aqiCategory); если её нет — она вычисляется по той же шкале
// (@alveola/domain).
import { aqiCategoryInfo, classifyAqi, type AqiCategory } from '@alveola/domain';
import { Badge, Group, Text } from '@mantine/core';

interface AqiBadgeProps {
  aqi: number;
  category?: AqiCategory;
}

export function AqiBadge({ aqi, category }: AqiBadgeProps) {
  const info = category === undefined ? classifyAqi(aqi) : aqiCategoryInfo(category);
  return (
    <Group gap={6} wrap="nowrap">
      {/* autoContrast: текст чёрный или белый по яркости подложки —
          на жёлтой «Приемлемое» белый текст нечитаем, на бордовой
          «Опасно» нечитаем чёрный. */}
      <Badge color={info.color} autoContrast radius="sm" miw={44}>
        {aqi}
      </Badge>
      <Text size="sm">{info.label}</Text>
    </Group>
  );
}
