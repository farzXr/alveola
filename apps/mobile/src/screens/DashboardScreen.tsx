// Текущие показания (US-901, US-905): по карточке на устройство —
// индекс и его категория цветом, CO₂, температура, влажность, состояние
// подключения, признак устаревания и открытые тревоги. Нажатие —
// история устройства. Список обновляется раз в 30 с и жестом «потянуть».
import { aqiCategoryInfo, classifyAqi, formatMetric, type DashboardRow } from '@alveola/domain';
import { FlatList, RefreshControl, StyleSheet, Text, View } from 'react-native';
import { Badge, Card, ErrorMessage, Loading } from '../components.tsx';
import { useDashboard } from '../data.ts';
import { formatDateTime } from '../format.ts';
import { useNavigation } from '../navigation.tsx';
import { colors, space } from '../theme.ts';

const CONNECTIVITY: Record<DashboardRow['connectivity']['status'], { label: string; color: string }> = {
  online: { label: 'В сети', color: colors.success },
  offline: { label: 'Нет связи', color: colors.danger },
  unknown: { label: 'Нет сведений', color: colors.muted },
};

/** Тёмный текст на светлых цветах категорий (жёлтый, светло-зелёный), белый — на тёмных. */
function textOn(color: string): string {
  return ['#00e400', '#ffff00', '#ff7e00'].includes(color) ? colors.text : '#fff';
}

export function DeviceRow({ row, onPress }: { row: DashboardRow; onPress: () => void }) {
  const { reading, connectivity } = row;
  const category =
    reading === undefined
      ? undefined
      : reading.aqiCategory !== undefined
        ? aqiCategoryInfo(reading.aqiCategory)
        : classifyAqi(reading.aqi);
  const status = CONNECTIVITY[connectivity.status];
  return (
    <Card label={row.name} onPress={onPress}>
      <View style={styles.header}>
        <Text style={styles.name}>{row.name}</Text>
        <Badge label={status.label} color={status.color} />
      </View>
      {reading === undefined || category === undefined ? (
        <Text style={styles.muted}>Показаний ещё нет</Text>
      ) : (
        <>
          <View style={styles.header}>
            <Text style={styles.aqi}>Индекс {formatMetric('aqi', reading.aqi)}</Text>
            <Badge label={category.label} color={category.color} textColor={textOn(category.color)} />
          </View>
          <Text style={styles.values}>
            {[
              reading.co2Ppm === undefined ? undefined : `CO₂ ${formatMetric('co2Ppm', reading.co2Ppm)}`,
              reading.temperatureC === undefined ? undefined : formatMetric('temperatureC', reading.temperatureC),
              reading.humidityPct === undefined ? undefined : formatMetric('humidityPct', reading.humidityPct),
            ]
              .filter((v) => v !== undefined)
              .join(' · ')}
          </Text>
          <Text style={reading.stale === true ? styles.stale : styles.muted}>
            {reading.stale === true ? 'Показание устарело: ' : 'Обновлено '}
            {formatDateTime(reading.observedAt)}
          </Text>
          {(reading.activeAlertCount ?? 0) > 0 && (
            <Text style={styles.alerts}>Открытых тревог: {reading.activeAlertCount}</Text>
          )}
        </>
      )}
    </Card>
  );
}

export function DashboardScreen({ orgId }: { orgId: string }) {
  const query = useDashboard(orgId);
  const nav = useNavigation();
  if (query.isPending) return <Loading />;
  if (query.isError) return <ErrorMessage error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <FlatList
      data={query.data}
      keyExtractor={(row) => row.device.deviceId}
      contentContainerStyle={styles.list}
      refreshControl={<RefreshControl refreshing={query.isRefetching} onRefresh={() => void query.refetch()} />}
      ListEmptyComponent={<Text style={styles.empty}>В организации пока нет устройств.</Text>}
      renderItem={({ item }) => (
        <DeviceRow
          row={item}
          onPress={() => {
            nav.open({ name: 'device', deviceId: item.device.deviceId, title: item.name });
          }}
        />
      )}
    />
  );
}

const styles = StyleSheet.create({
  list: { paddingVertical: space.sm },
  header: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', marginBottom: space.xs },
  name: { fontSize: 17, fontWeight: '600', color: colors.text, flexShrink: 1 },
  aqi: { fontSize: 15, color: colors.text },
  values: { fontSize: 15, color: colors.text, marginBottom: space.xs },
  muted: { color: colors.muted, fontSize: 13 },
  stale: { color: colors.warning, fontSize: 13 },
  alerts: { color: colors.danger, fontSize: 13, marginTop: space.xs },
  empty: { textAlign: 'center', color: colors.muted, marginTop: space.xl },
});
