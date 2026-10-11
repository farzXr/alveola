// Состояние подключения устройства (FR-16): в сети, не в сети, нет
// сведений. unknown — не «не в сети»: устройство ни разу не подключалось
// или индекс присутствия утрачен и ещё не засеян (контракт, схема
// DeviceStatus), и показывать его как офлайн значило бы утверждать больше,
// чем известно.
import type { Schema } from '@alveola/api-client';
import { Badge } from '@mantine/core';
import { formatDateTime } from '../format.ts';

type Status = Schema<'DeviceStatus'>['status'];

const VIEW: Record<Status, { label: string; color: string }> = {
  online: { label: 'в сети', color: 'teal' },
  offline: { label: 'не в сети', color: 'red' },
  unknown: { label: 'нет сведений', color: 'gray' },
};

export function ConnectivityBadge({ status }: { status: Schema<'DeviceStatus'> }) {
  const view = VIEW[status.status];
  const seen = status.lastSeenAt ? `Последний сигнал: ${formatDateTime(status.lastSeenAt)}` : undefined;
  return (
    <Badge color={view.color} variant="light" title={seen}>
      {view.label}
    </Badge>
  );
}
