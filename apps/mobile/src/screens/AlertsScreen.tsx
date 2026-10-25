// Открытые тревоги (FR-31): активные и подтверждённые, новые первыми,
// с устройством, важностью и временем срабатывания. Нажатие — карточка
// тревоги с подтверждением.
import { FlatList, RefreshControl, StyleSheet, Text, View } from 'react-native';
import { ALERT_STATES, SEVERITIES, describeAlert } from '../alerts.ts';
import { Badge, Card, ErrorMessage, Loading } from '../components.tsx';
import { useDashboard, useOpenAlerts, type Alert } from '../data.ts';
import { formatDateTime } from '../format.ts';
import { useNavigation } from '../navigation.tsx';
import { colors, space } from '../theme.ts';

export function stateColor(alert: Alert): string {
  if (alert.state === 'firing') return alert.severity === 'critical' ? colors.danger : colors.warning;
  return alert.state === 'acknowledged' ? colors.primary : colors.muted;
}

export function AlertsScreen({ orgId }: { orgId: string }) {
  const alerts = useOpenAlerts(orgId);
  // Подписи устройств — из данных дашборда (тот же запрос и кэш).
  const dashboard = useDashboard(orgId);
  const nav = useNavigation();
  const names = new Map((dashboard.data ?? []).map((r) => [r.device.deviceId, r.name]));
  if (alerts.isPending) return <Loading />;
  if (alerts.isError) return <ErrorMessage error={alerts.error} onRetry={() => void alerts.refetch()} />;
  return (
    <FlatList
      data={alerts.data}
      keyExtractor={(a) => a.id}
      contentContainerStyle={styles.list}
      refreshControl={<RefreshControl refreshing={alerts.isRefetching} onRefresh={() => void alerts.refetch()} />}
      ListEmptyComponent={<Text style={styles.empty}>Открытых тревог нет.</Text>}
      renderItem={({ item }) => (
        <Card
          label={describeAlert(item)}
          onPress={() => {
            nav.open({ name: 'alert', alertId: item.id });
          }}
        >
          <View style={styles.header}>
            <Badge label={ALERT_STATES[item.state]} color={stateColor(item)} />
            <Text style={styles.muted}>{formatDateTime(item.triggeredAt)}</Text>
          </View>
          <Text style={styles.title}>{describeAlert(item)}</Text>
          <Text style={styles.muted}>
            {names.get(item.deviceId) ?? 'Устройство'} · {SEVERITIES[item.severity]}
          </Text>
        </Card>
      )}
    />
  );
}

const styles = StyleSheet.create({
  list: { paddingVertical: space.sm },
  header: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', marginBottom: space.xs },
  title: { fontSize: 16, color: colors.text, marginBottom: space.xs },
  muted: { color: colors.muted, fontSize: 13 },
  empty: { textAlign: 'center', color: colors.muted, marginTop: space.xl },
});
