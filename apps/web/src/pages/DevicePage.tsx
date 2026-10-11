// Страница устройства: правила тревог устройства (US-501) и история
// показаний за выбранный период (US-902, FR-25). Выбор периода,
// разрешения (сырые показания, часовые и суточные агрегаты) и
// показателя; график — uPlot.
//
// Правила — над графиком: от открытия страницы до сохранённого правила
// не больше трёх действий (NFR-USAB-1) — «Добавить правило», порог (для
// CO₂ форма уже предлагает 1000 ppm), «Сохранить».
//
// Под названием — площадка устройства (US-206, FR-54) и «Изменить
// площадку» для тех, у кого право device.manage на устройство (роли
// организации и администратор площадки устройства). Администратор
// площадки, открепивший устройство, теряет к нему доступ (FR-10a) —
// после открепления экран уводит его к перечню устройств.
//
// Экран загружается лениво (routes.tsx): uPlot нужен только здесь и не
// входит в начальную загрузку приложения.
import { unwrap } from '@alveola/api-client';
import {
  Alert,
  Anchor,
  Button,
  Center,
  Group,
  Loader,
  Paper,
  SegmentedControl,
  Stack,
  Text,
  TextInput,
  Title,
} from '@mantine/core';
import { useQuery } from '@tanstack/react-query';
import { useMemo, useState, type SubmitEvent } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import { api } from '../api.ts';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { HistoryChart } from '../components/HistoryChart.tsx';
import { PlaceDeviceDialog } from '../components/PlaceDeviceDialog.tsx';
import { RulesSection } from '../components/RulesSection.tsx';
import { formatDateTime, formatDuration } from '../format.ts';
import {
  METRICS,
  RESOLUTIONS,
  buildChart,
  useHistory,
  type ChartData,
  type HistoryRange,
  type HistoryResult,
  type Metric,
  type Resolution,
} from '../history.ts';
import { PATHS, sitePath } from '../paths.ts';
import { can, useAccess } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';
import { siteNames, useSites } from '../sites.ts';

const DAY = 86_400;

/** Готовые периоды; «Свой период» — поля начала и конца. */
const PRESETS: { value: string; label: string; seconds: number }[] = [
  { value: '24h', label: '24 ч', seconds: DAY },
  { value: '7d', label: '7 сут', seconds: 7 * DAY },
  { value: '30d', label: '30 сут', seconds: 30 * DAY },
  { value: '90d', label: '90 сут', seconds: 90 * DAY },
  { value: '365d', label: 'Год', seconds: 365 * DAY },
];

const CUSTOM = 'custom';

// По умолчанию — неделя по часам: разрешение hour — значение контракта по
// умолчанию, неделя — привычный отчётный период (US-902: «подготовить
// отчётность»), 168 точек читаются без увеличения.
const DEFAULT_PRESET = '7d';
const DEFAULT_RESOLUTION: Resolution = 'hour';

/** Значение поля datetime-local (местное время) из метки времени. */
function localInput(ms: number): string {
  const d = new Date(ms - new Date(ms).getTimezoneOffset() * 60_000);
  return d.toISOString().slice(0, 16);
}

function useDevice(orgId: string, deviceId: string) {
  return useQuery({
    queryKey: ['device', orgId, deviceId],
    queryFn: () => unwrap(api.GET('/organizations/{orgId}/devices/{deviceId}', { params: { path: { orgId, deviceId } } })),
  });
}

/** Пояснения к графику: перезапрос в другом разрешении, срок хранения, смена методики. */
function Notices({ result, chart, metric }: { result: HistoryResult; chart: ChartData; metric: Metric }) {
  const { history, rejected } = result;
  return (
    <>
      {rejected && (
        <Alert color="blue" title="Разрешение изменено">
          Разрешение «{RESOLUTIONS[rejected.resolution]}» недоступно для выбранного периода
          {rejected.maxWindowSeconds === undefined ? '' : ` (окно не шире ${formatDuration(rejected.maxWindowSeconds)})`}:
          показаны данные «{RESOLUTIONS[history.resolution]}».
        </Alert>
      )}
      {history.availableFrom && (
        <Alert color="gray" title="Часть периода недоступна">
          Данные доступны с {formatDateTime(history.availableFrom)}: более ранние показания удалены по сроку хранения
          тарифа.
        </Alert>
      )}
      {metric === 'aqi' && chart.boundaries.length > 0 && (
        <Alert color="yellow" title="Смена методики расчёта индекса">
          В периоде сменилась методика расчёта индекса (версии {history.aqiFormulaVersions.join(' → ')}): значения до и
          после отметки на графике сопоставимы не полностью.
          {chart.boundaries.map((b) => (
            <Text key={`${b.x}-${b.to}`} size="sm" mt={4}>
              Смена методики {b.from} → {b.to}: {formatDateTime(b.x * 1000)}
            </Text>
          ))}
        </Alert>
      )}
    </>
  );
}

function History({ orgId, deviceId }: { orgId: string; deviceId: string }) {
  const [preset, setPreset] = useState(DEFAULT_PRESET);
  const [range, setRange] = useState<HistoryRange>({ kind: 'last', seconds: 7 * DAY });
  const [resolution, setResolution] = useState<Resolution>(DEFAULT_RESOLUTION);
  const [metric, setMetric] = useState<Metric>('co2Ppm');
  const [customFrom, setCustomFrom] = useState('');
  const [customTo, setCustomTo] = useState('');
  const [customError, setCustomError] = useState<string | null>(null);

  const history = useHistory(orgId, deviceId, range, resolution);
  const result = history.data;
  const chart = useMemo(() => (result ? buildChart(result.history, metric) : undefined), [result, metric]);

  const choosePreset = (value: string) => {
    setPreset(value);
    const found = PRESETS.find((p) => p.value === value);
    if (found) {
      setRange({ kind: 'last', seconds: found.seconds });
      return;
    }
    // «Свой период»: поля заполняются текущим окном, запрос — по кнопке.
    const now = Date.now();
    const seconds = range.kind === 'last' ? range.seconds : DAY;
    setCustomFrom(localInput(now - seconds * 1000));
    setCustomTo(localInput(now));
  };

  const applyCustom = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const from = new Date(customFrom);
    const to = new Date(customTo);
    if (Number.isNaN(from.getTime()) || Number.isNaN(to.getTime())) {
      setCustomError('Укажите начало и конец периода');
      return;
    }
    if (from >= to) {
      setCustomError('Начало периода должно быть раньше конца');
      return;
    }
    setCustomError(null);
    setRange({ kind: 'custom', from: from.toISOString(), to: to.toISOString() });
  };

  return (
    <Stack>
      <Group gap="md" align="flex-end" wrap="wrap">
        <Stack gap={4}>
          <Text size="sm" fw={500}>
            Период
          </Text>
          <SegmentedControl
            aria-label="Период"
            value={preset}
            onChange={choosePreset}
            data={[...PRESETS.map(({ value, label }) => ({ value, label })), { value: CUSTOM, label: 'Свой' }]}
          />
        </Stack>
        <Stack gap={4}>
          <Text size="sm" fw={500}>
            Разрешение
          </Text>
          <SegmentedControl
            aria-label="Разрешение"
            value={resolution}
            onChange={(value) => {
              setResolution(value);
            }}
            data={(Object.keys(RESOLUTIONS) as Resolution[]).map((value) => ({ value, label: RESOLUTIONS[value] }))}
          />
        </Stack>
        <Stack gap={4}>
          <Text size="sm" fw={500}>
            Показатель
          </Text>
          <SegmentedControl
            aria-label="Показатель"
            value={metric}
            onChange={(value) => {
              setMetric(value);
            }}
            data={(Object.keys(METRICS) as Metric[]).map((value) => ({ value, label: METRICS[value].label }))}
          />
        </Stack>
        {history.isFetching && <Loader size="sm" aria-label="Загрузка истории" />}
      </Group>

      {preset === CUSTOM && (
        <form onSubmit={applyCustom} noValidate>
          <Group align="flex-start" gap="sm">
            <TextInput
              type="datetime-local"
              label="Начало"
              value={customFrom}
              onChange={(event) => {
                setCustomFrom(event.currentTarget.value);
              }}
            />
            <TextInput
              type="datetime-local"
              label="Конец"
              value={customTo}
              onChange={(event) => {
                setCustomTo(event.currentTarget.value);
              }}
              error={customError}
            />
            <Button type="submit" mt={25}>
              Показать
            </Button>
          </Group>
        </form>
      )}

      {history.isError && <ErrorAlert error={history.error} title="Не удалось загрузить историю" />}
      {history.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка истории" />
        </Center>
      )}
      {result && chart && (
        <>
          <Notices result={result} chart={chart} metric={metric} />
          {chart.xs.length === 0 ? (
            <Paper withBorder p="xl">
              <Text c="dimmed">
                {result.history.availableFrom ? 'За доступную часть периода показаний нет.' : 'За выбранный период показаний нет.'}
              </Text>
            </Paper>
          ) : (
            <Paper withBorder p="sm">
              <HistoryChart chart={chart} metric={metric} />
            </Paper>
          )}
          <Text size="sm" c="dimmed">
            {chart.xs.length} точек · {RESOLUTIONS[result.history.resolution]} · {formatDateTime(result.from)} —{' '}
            {formatDateTime(result.to)}
          </Text>
        </>
      )}
    </Stack>
  );
}

export function DevicePage() {
  const orgId = useOrganizationId();
  const { deviceId = '' } = useParams();
  const device = useDevice(orgId, deviceId);
  const access = useAccess();
  const navigate = useNavigate();
  const sites = useSites(orgId);
  const names = siteNames(sites.data);
  // Окно площадки: opened и ключ открытия, как у окон перечня устройств.
  const [placing, setPlacing] = useState(false);
  const [session, setSession] = useState(0);

  return (
    <Stack>
      <Anchor component={Link} to={PATHS.dashboard} size="sm">
        ← Дашборд
      </Anchor>
      {device.isPending && <Loader aria-label="Загрузка устройства" />}
      {device.isError && <ErrorAlert error={device.error} title="Устройство недоступно" />}
      {device.data && (
        <>
          <Group justify="space-between" align="flex-start">
            <div>
              <Title order={2}>{device.data.room ?? device.data.serialNumber}</Title>
              <Text size="sm" c="dimmed">
                Серийный номер {device.data.serialNumber}
              </Text>
              <Text size="sm">
                Площадка:{' '}
                {device.data.siteId === null ? (
                  'не закреплено'
                ) : (
                  <Anchor component={Link} to={sitePath(device.data.siteId)}>
                    {names.get(device.data.siteId) ?? '…'}
                  </Anchor>
                )}
              </Text>
            </div>
            {can(access, 'placeDevice', device.data.siteId) && (
              <Button
                variant="default"
                onClick={() => {
                  setSession((n) => n + 1);
                  setPlacing(true);
                }}
              >
                Изменить площадку
              </Button>
            )}
          </Group>
          <RulesSection orgId={orgId} deviceId={deviceId} siteId={device.data.siteId} />
          <Title order={3}>История показаний</Title>
          <History orgId={orgId} deviceId={deviceId} />
          <PlaceDeviceDialog
            key={session}
            orgId={orgId}
            opened={placing}
            device={device.data}
            name={device.data.room ?? device.data.serialNumber}
            sites={sites.data ?? []}
            onClose={() => {
              setPlacing(false);
            }}
            onPlaced={(placed) => {
              // Нераспределённое устройство без роли организации недоступно.
              if (placed.siteId === null && access.orgRole === undefined) void navigate(PATHS.devices);
            }}
          />
        </>
      )}
    </Stack>
  );
}
