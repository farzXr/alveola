// Карточка тревоги и подтверждение (US-602, FR-22a, FR-29):
// подтверждение прекращает напоминания. Кнопка — только у активной
// тревоги. Право device.acknowledge сервер проверяет сам: наблюдатель
// получит 403, и экран скажет об этом словами (решение R2.7.2 —
// таблицы прав веб-клиента, apps/web/src/permissions.ts, в приложение не
// копируются: кнопка без права встречается редко, а копия разошлась бы
// со схемой отношений).
import { ApiError } from '@alveola/api-client';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { ALERT_STATES, SEVERITIES, describeAlert } from '../alerts.ts';
import { Badge, Button, ErrorMessage, Loading, errorText } from '../components.tsx';
import { useAcknowledge, useAlert } from '../data.ts';
import { formatDateTime } from '../format.ts';
import { colors, space } from '../theme.ts';
import { stateColor } from './AlertsScreen.tsx';

/** Отказ подтверждения словами: закрытая тревога — 409 (R0.7.2). */
export function acknowledgeError(error: unknown): string {
  if (error instanceof ApiError && error.status === 409) return 'Тревога уже закрыта.';
  return errorText(error);
}

export function AlertScreen({ orgId, alertId }: { orgId: string; alertId: string }) {
  const query = useAlert(orgId, alertId);
  const ack = useAcknowledge(orgId);
  if (query.isPending) return <Loading />;
  if (query.isError) return <ErrorMessage error={query.error} onRetry={() => void query.refetch()} />;
  const alert = query.data;
  return (
    <ScrollView contentContainerStyle={styles.root}>
      <View style={styles.header}>
        <Badge label={ALERT_STATES[alert.state]} color={stateColor(alert)} />
        <Text style={styles.muted}>{SEVERITIES[alert.severity]}</Text>
      </View>
      <Text style={styles.title}>{describeAlert(alert)}</Text>
      <Text style={styles.line}>Сработала: {formatDateTime(alert.triggeredAt)}</Text>
      {alert.repeatIndex > 0 && <Text style={styles.line}>Напоминаний отправлено: {alert.repeatIndex}</Text>}
      {alert.acknowledgedAt != null && (
        <Text style={styles.line}>Подтверждена: {formatDateTime(alert.acknowledgedAt)}</Text>
      )}
      {alert.resolvedAt != null && <Text style={styles.line}>Закрыта: {formatDateTime(alert.resolvedAt)}</Text>}
      {alert.state === 'firing' && (
        <Button
          title={ack.isPending ? 'Подтверждение…' : 'Подтвердить'}
          disabled={ack.isPending}
          onPress={() => {
            ack.mutate(alert.id);
          }}
        />
      )}
      {ack.isError && (
        <Text accessibilityRole="alert" style={styles.error}>
          {acknowledgeError(ack.error)}
        </Text>
      )}
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  root: { padding: space.lg },
  header: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', marginBottom: space.md },
  title: { fontSize: 20, fontWeight: '600', color: colors.text, marginBottom: space.md },
  line: { fontSize: 15, color: colors.text, marginBottom: space.xs },
  muted: { color: colors.muted, fontSize: 13 },
  error: { color: colors.danger, marginTop: space.sm },
});
