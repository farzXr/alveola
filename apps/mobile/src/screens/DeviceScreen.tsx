// История устройства за сутки (US-902): по строке на час — среднее CO₂,
// температура, влажность и максимум индекса с цветом категории. Полосы
// вместо графика: библиотеки графиков React Native — ещё нативный модуль
// (SVG или Skia), а 24 точек полосами длины по максимуму индекса хватает,
// чтобы увидеть, когда воздух был плохим. Подробный график — веб-клиент.
import { classifyAqi, formatMetric, AQI_MAX } from '@alveola/domain';
import { FlatList, StyleSheet, Text, View } from 'react-native';
import { ErrorMessage, Loading } from '../components.tsx';
import { useHistory, type AggregatePoint } from '../data.ts';
import { formatTime } from '../format.ts';
import { colors, space } from '../theme.ts';

export function HourRow({ point }: { point: AggregatePoint }) {
  const aqi = point.aqi;
  const category = aqi === undefined ? undefined : classifyAqi(aqi.max);
  return (
    <View style={styles.row}>
      <Text style={styles.time}>{formatTime(point.timestamp)}</Text>
      <View style={styles.cell}>
        <Text style={styles.values}>
          {[
            point.co2Ppm === undefined ? undefined : `CO₂ ${formatMetric('co2Ppm', point.co2Ppm.avg)}`,
            point.temperatureC === undefined ? undefined : formatMetric('temperatureC', point.temperatureC.avg),
            point.humidityPct === undefined ? undefined : formatMetric('humidityPct', point.humidityPct.avg),
          ]
            .filter((v) => v !== undefined)
            .join(' · ')}
        </Text>
        {aqi !== undefined && category !== undefined && (
          <View style={styles.track}>
            <View
              accessibilityLabel={`Индекс до ${formatMetric('aqi', aqi.max)}: ${category.label}`}
              style={[styles.bar, { width: `${Math.max(2, (aqi.max / AQI_MAX) * 100)}%`, backgroundColor: category.color }]}
            />
          </View>
        )}
      </View>
    </View>
  );
}

export function DeviceScreen({ orgId, deviceId, title }: { orgId: string; deviceId: string; title: string }) {
  const query = useHistory(orgId, deviceId);
  if (query.isPending) return <Loading />;
  if (query.isError) return <ErrorMessage error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <FlatList
      data={query.data}
      keyExtractor={(p) => `${p.timestamp}-${p.aqiFormulaVersion}`}
      ListHeaderComponent={
        <View style={styles.headerBox}>
          <Text style={styles.title}>{title}</Text>
          <Text style={styles.muted}>Последние сутки, средние значения за час; полоса — максимум индекса</Text>
        </View>
      }
      ListEmptyComponent={<Text style={styles.empty}>За сутки показаний не было.</Text>}
      renderItem={({ item }) => <HourRow point={item} />}
    />
  );
}

const styles = StyleSheet.create({
  headerBox: { padding: space.lg },
  title: { fontSize: 20, fontWeight: '600', color: colors.text },
  muted: { color: colors.muted, fontSize: 13, marginTop: space.xs },
  row: {
    flexDirection: 'row',
    paddingHorizontal: space.lg,
    paddingVertical: space.sm,
    borderBottomWidth: StyleSheet.hairlineWidth,
    borderBottomColor: colors.border,
  },
  time: { width: 56, color: colors.muted, fontSize: 14 },
  cell: { flex: 1 },
  values: { fontSize: 14, color: colors.text },
  track: { height: 6, backgroundColor: colors.border, borderRadius: 3, marginTop: space.xs },
  bar: { height: 6, borderRadius: 3 },
  empty: { textAlign: 'center', color: colors.muted, marginTop: space.xl },
});
