// Пороговые правила тревог (US-501, FR-21, FR-21a, FR-52): перечень,
// создание, изменение с проверкой версии, удаление; модель формы правила.
//
// Правила контракта, которые клиент обязан соблюдать:
//   - создаётся правило устройства (scope: device); правила площадки — с
//     площадками (R1.3), до них сервер отвечает 404;
//   - изменение — только с If-Match из ETag карточки (getRule) или
//     предыдущего изменения; устаревшая версия — 412 precondition-failed,
//     и правило нужно перечитать (чужое изменение не теряется молча);
//   - в теле изменения отсутствующее поле не меняется, а null у
//     hysteresisValue, forDurationSec и repeatIntervalSec возвращает
//     значение по умолчанию (ThresholdRuleUpdate);
//   - ненулевой период напоминания — не меньше 300 с (422
//     /repeatIntervalSec); исчерпан предел правил на устройство — 429
//     quota-exceeded с ресурсом rules.
import { unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { formatDuration, formatNumber, inputNumber, parseNumber } from './format.ts';
import { METRICS, type Metric } from './history.ts';

export type Operator = Schema<'ThresholdRuleCommon'>['operator'];
export type Severity = NonNullable<Schema<'ThresholdRuleCommon'>['severity']>;
export type RuleUpdate = Schema<'ThresholdRuleUpdate'>;

/**
 * Правило в ответе сервера. Порождённый тип ThresholdRule для клиента
 * непригоден: openapi-typescript для allOf со схемой-дискриминатором
 * подставляет scope: 'ThresholdRule' и теряет deviceId и siteId (Omit по
 * объединению DeviceScopedRule | SiteScopedRule оставляет только общие
 * поля). Здесь — тот же ответ, записанный по схеме: общие поля правила и
 * один из вариантов уровня.
 */
export type ThresholdRule = Omit<Schema<'ThresholdRule'>, 'scope'> &
  (Schema<'DeviceScopedRule'> | Schema<'SiteScopedRule'>);

/** Ответ getRule/listRules/createRule/updateRule в типе ThresholdRule (см. выше). */
function asRule(rule: Schema<'ThresholdRule'>): ThresholdRule {
  return rule as unknown as ThresholdRule;
}

/** Правило и его версия (ETag) — для If-Match следующего изменения. */
export interface VersionedRule {
  rule: ThresholdRule;
  etag: string;
}

// --- Подписи и значения по умолчанию ---------------------------------------

export const OPERATORS: Record<Operator, { label: string; sign: string }> = {
  gt: { label: 'выше', sign: '>' },
  gte: { label: 'не ниже', sign: '≥' },
  lt: { label: 'ниже', sign: '<' },
  lte: { label: 'не выше', sign: '≤' },
};

export const SEVERITIES: Record<Severity, { label: string; color: string }> = {
  info: { label: 'Информация', color: 'blue' },
  warning: { label: 'Предупреждение', color: 'orange' },
  critical: { label: 'Критично', color: 'red' },
};

/** Выдержка до срабатывания по умолчанию, с (ThresholdRuleCommon.forDurationSec). */
export const DEFAULT_FOR_DURATION_SEC = 60;
/** Период напоминания по умолчанию, с (ThresholdRuleCommon.repeatIntervalSec). */
export const DEFAULT_REPEAT_INTERVAL_SEC = 900;
/** Наименьший ненулевой период напоминания, с (10c/11, intervalRule). */
export const MIN_REPEAT_INTERVAL_SEC = 300;
/** Наибольшая выдержка, с (схема: maximum 86400). */
export const MAX_FOR_DURATION_SEC = 86_400;
/** Критичность по умолчанию — значение сервера, если поле не задано (R0.7.1). */
export const DEFAULT_SEVERITY: Severity = 'warning';

/**
 * Порог, который форма предлагает для показателя: начало категории
 * «Вредно для чувствительных групп» (индекс 100) по таблице
 * 06-data-contracts.md, раздел 5.3. Для CO₂ это 1000 ppm — пример US-501
 * («co2_ppm > 1000»), так что правило из истории — два действия:
 * «Добавить правило» и «Сохранить» (NFR-USAB-1).
 */
export const SUGGESTED_THRESHOLDS: Record<Metric, number> = {
  co2Ppm: 1000,
  temperatureC: 26,
  humidityPct: 70,
  aqi: 100,
};

/**
 * Значение возврата по умолчанию (описание hysteresisValue): для gt и gte
 * — value − 0,05 × |value|, для lt и lte — value + 0,05 × |value|.
 */
export function defaultHysteresis(operator: Operator, value: number): number {
  const delta = 0.05 * Math.abs(value);
  return operator === 'lt' || operator === 'lte' ? value + delta : value - delta;
}

/** Значение показателя с единицей: «1 000 ppm», «26 °C», «70 %», «100». */
export function formatMetricValue(metric: Metric, value: number): string {
  const { unit, digits } = METRICS[metric];
  // Порог задаёт человек, и дробная часть у него значима (22,5 °C);
  // значение показания — float32 и округляется до точности показателя.
  const text = formatNumber(value, Math.max(digits, 2));
  return unit === '' ? text : `${text} ${unit}`;
}

/** Условие правила: «CO₂ > 1 000 ppm». */
export function ruleCondition(rule: Pick<ThresholdRule, 'metric' | 'operator' | 'value'>): string {
  return `${METRICS[rule.metric].label} ${OPERATORS[rule.operator].sign} ${formatMetricValue(rule.metric, rule.value)}`;
}

/** Период напоминания для человека: «каждые 15 мин» или «не напоминать». */
export function formatRepeat(seconds: number): string {
  return seconds === 0 ? 'не напоминать' : `каждые ${formatDuration(seconds)}`;
}

// --- Модель формы ------------------------------------------------------------

/**
 * Значения полей формы — строки, как их ввёл пользователь: пустое поле
 * гистерезиса, выдержки или периода означает «по умолчанию». Период
 * напоминания вводится в минутах — в секундах «900» читается хуже, чем
 * «15».
 */
export interface RuleFormValues {
  deviceId: string;
  metric: Metric;
  operator: Operator;
  value: string;
  hysteresis: string;
  forDuration: string;
  repeatMinutes: string;
  severity: Severity;
  enabled: boolean;
}

/** Разобранные значения формы: null — «по умолчанию». */
export interface RuleFields {
  deviceId: string;
  metric: Metric;
  operator: Operator;
  value: number;
  hysteresisValue: number | null;
  forDurationSec: number | null;
  repeatIntervalSec: number | null;
  severity: Severity;
  enabled: boolean;
}

/** Ключи ошибок — имена полей контракта, как в указателях ответа 422. */
export type RuleFieldErrors = Partial<Record<keyof RuleFields, string>>;

/** Новое правило: CO₂ выше 1000 ppm, остальное — по умолчанию. */
export function newRuleForm(deviceId: string): RuleFormValues {
  return {
    deviceId,
    metric: 'co2Ppm',
    operator: 'gt',
    value: inputNumber(SUGGESTED_THRESHOLDS.co2Ppm),
    hysteresis: '',
    forDuration: '',
    repeatMinutes: '',
    severity: DEFAULT_SEVERITY,
    enabled: true,
  };
}

/**
 * Значения правила в той же форме, что даёт разбор формы (parseRuleForm):
 * исходная точка для тела изменения — поля, которых пользователь не
 * трогал, совпадают с ней и в PATCH не попадают.
 */
export function ruleFields(rule: ThresholdRule): RuleFields {
  return {
    deviceId: rule.scope === 'device' ? rule.deviceId : '',
    metric: rule.metric,
    operator: rule.operator,
    value: rule.value,
    hysteresisValue: rule.hysteresisValue ?? null,
    forDurationSec: rule.forDurationSec ?? DEFAULT_FOR_DURATION_SEC,
    repeatIntervalSec: rule.repeatIntervalSec ?? DEFAULT_REPEAT_INTERVAL_SEC,
    severity: rule.severity ?? DEFAULT_SEVERITY,
    enabled: rule.enabled,
  };
}

/** Форма изменения существующего правила. */
export function ruleForm(rule: ThresholdRule): RuleFormValues {
  const f = ruleFields(rule);
  return {
    deviceId: f.deviceId,
    metric: f.metric,
    operator: f.operator,
    value: inputNumber(f.value),
    hysteresis: f.hysteresisValue === null ? '' : inputNumber(f.hysteresisValue),
    forDuration: String(f.forDurationSec),
    // Период, заданный не целыми минутами (через API), показывается
    // дробью — 450 с → «7,5», а не округляется до минуты: иначе
    // нетронутое поле отличалось бы от правила.
    repeatMinutes: inputNumber(Math.round(((f.repeatIntervalSec ?? 0) / 60) * 100) / 100),
    severity: f.severity,
    enabled: f.enabled,
  };
}

/**
 * Проверка формы до запроса: те же ограничения, что у сервера (схема
 * ThresholdRuleCommon, инварианты правила R0.7.1), — чтобы ошибка была
 * видна сразу под полем. Сервер проверяет всё заново (422).
 */
export function parseRuleForm(values: RuleFormValues): { fields?: RuleFields; errors: RuleFieldErrors } {
  const errors: RuleFieldErrors = {};
  if (values.deviceId === '') errors.deviceId = 'Выберите устройство';

  const value = parseNumber(values.value);
  if (value === undefined) errors.value = 'Укажите порог числом';

  let hysteresisValue: number | null = null;
  if (values.hysteresis.trim() !== '') {
    const h = parseNumber(values.hysteresis);
    if (h === undefined) {
      errors.hysteresisValue = 'Значение возврата — число или пусто (по умолчанию)';
    } else {
      hysteresisValue = h;
      const up = values.operator === 'gt' || values.operator === 'gte';
      if (value !== undefined && up && h > value) errors.hysteresisValue = 'Для условий «выше» — не выше порога';
      if (value !== undefined && !up && h < value) errors.hysteresisValue = 'Для условий «ниже» — не ниже порога';
    }
  }

  let forDurationSec: number | null = null;
  if (values.forDuration.trim() !== '') {
    const d = parseNumber(values.forDuration);
    if (d === undefined || !Number.isInteger(d) || d < 0 || d > MAX_FOR_DURATION_SEC) {
      errors.forDurationSec = `Целое число секунд от 0 до ${MAX_FOR_DURATION_SEC}`;
    } else {
      forDurationSec = d;
    }
  }

  let repeatIntervalSec: number | null = null;
  if (values.repeatMinutes.trim() !== '') {
    const m = parseNumber(values.repeatMinutes);
    const seconds = m === undefined ? undefined : Math.round(m * 60);
    if (seconds === undefined || seconds < 0 || (seconds > 0 && seconds < MIN_REPEAT_INTERVAL_SEC)) {
      errors.repeatIntervalSec = `0 (не напоминать) или не меньше ${MIN_REPEAT_INTERVAL_SEC / 60} мин`;
    } else {
      repeatIntervalSec = seconds;
    }
  }

  if (value === undefined || Object.keys(errors).length > 0) return { errors };
  return {
    errors,
    fields: {
      deviceId: values.deviceId,
      metric: values.metric,
      operator: values.operator,
      value,
      hysteresisValue,
      forDurationSec,
      repeatIntervalSec,
      severity: values.severity,
      enabled: values.enabled,
    },
  };
}

/** Тело createRule: правило устройства; null — значение по умолчанию. */
export function createRequest(fields: RuleFields): Schema<'DeviceScopedRule'> {
  return {
    scope: 'device',
    deviceId: fields.deviceId,
    metric: fields.metric,
    operator: fields.operator,
    value: fields.value,
    hysteresisValue: fields.hysteresisValue,
    forDurationSec: fields.forDurationSec,
    repeatIntervalSec: fields.repeatIntervalSec,
    severity: fields.severity,
  };
}

/**
 * Тело updateRule: только поля, изменённые относительно исходной формы.
 * Отсутствие поля сервер понимает как «не менять», null — как «вернуть
 * значение по умолчанию» (поле очищено). Показатель и устройство
 * изменением не меняются (их нет в ThresholdRuleUpdate). Пустой объект —
 * изменять нечего.
 */
export function updateRequest(initial: RuleFields, next: RuleFields): RuleUpdate {
  const patch: RuleUpdate = {};
  if (next.operator !== initial.operator) patch.operator = next.operator;
  if (next.value !== initial.value) patch.value = next.value;
  if (next.hysteresisValue !== initial.hysteresisValue) patch.hysteresisValue = next.hysteresisValue;
  if (next.forDurationSec !== initial.forDurationSec) patch.forDurationSec = next.forDurationSec;
  if (next.repeatIntervalSec !== initial.repeatIntervalSec) patch.repeatIntervalSec = next.repeatIntervalSec;
  if (next.severity !== initial.severity) patch.severity = next.severity;
  if (next.enabled !== initial.enabled) patch.enabled = next.enabled;
  return patch;
}

/**
 * Что изменилось в правиле между двумя версиями — для пояснения после 412:
 * форма перечитала правило, и пользователь видит, чьи изменения она
 * теперь показывает.
 */
export function ruleChanges(before: ThresholdRule, after: ThresholdRule): string[] {
  const out: string[] = [];
  const fmt = (v: number) => formatMetricValue(after.metric, v);
  if (before.operator !== after.operator || before.value !== after.value) {
    out.push(`условие: ${ruleCondition(before)} → ${ruleCondition(after)}`);
  }
  const h = (r: ThresholdRule) => (r.hysteresisValue == null ? 'по умолчанию' : fmt(r.hysteresisValue));
  if (h(before) !== h(after)) out.push(`значение возврата: ${h(before)} → ${h(after)}`);
  const d = (r: ThresholdRule) => `${r.forDurationSec ?? DEFAULT_FOR_DURATION_SEC} с`;
  if (d(before) !== d(after)) out.push(`выдержка: ${d(before)} → ${d(after)}`);
  const p = (r: ThresholdRule) => formatRepeat(r.repeatIntervalSec ?? DEFAULT_REPEAT_INTERVAL_SEC);
  if (p(before) !== p(after)) out.push(`напоминания: ${p(before)} → ${p(after)}`);
  const s = (r: ThresholdRule) => SEVERITIES[r.severity ?? DEFAULT_SEVERITY].label;
  if (s(before) !== s(after)) out.push(`критичность: ${s(before)} → ${s(after)}`);
  if (before.enabled !== after.enabled) out.push(after.enabled ? 'правило включено' : 'правило выключено');
  return out;
}

// --- Запросы -----------------------------------------------------------------

/** Наибольшая страница listRules (контракт, параметр limit). */
const RULE_PAGE = 200;

export function rulesQueryKey(orgId: string, deviceId?: string) {
  return deviceId === undefined ? (['rules', orgId] as const) : (['rules', orgId, deviceId] as const);
}

async function listAllRules(orgId: string, deviceId: string | undefined): Promise<ThresholdRule[]> {
  const rules: ThresholdRule[] = [];
  let cursor: string | undefined;
  for (;;) {
    const page = await unwrap(
      api.GET('/organizations/{orgId}/rules', {
        params: { path: { orgId }, query: { deviceId, limit: RULE_PAGE, cursor } },
      }),
    );
    rules.push(...page.items.map(asRule));
    const next = page.nextCursor ?? undefined;
    if (next === undefined || next === cursor) return rules;
    cursor = next;
  }
}

/** Правила организации или одного устройства (listRules, фильтр deviceId). */
export function useRules(orgId: string, deviceId?: string) {
  return useQuery({ queryKey: rulesQueryKey(orgId, deviceId), queryFn: () => listAllRules(orgId, deviceId) });
}

// Ответ с данными и версией. ETag браузер отдаёт и без
// Access-Control-Expose-Headers: запрос идёт на тот же источник (BFF).
async function versioned<R extends { data?: Schema<'ThresholdRule'>; error?: unknown; response: Response }>(
  request: Promise<R>,
): Promise<VersionedRule> {
  const result = await request;
  const rule = await unwrap(Promise.resolve(result));
  return { rule: asRule(rule as Schema<'ThresholdRule'>), etag: result.response.headers.get('ETag') ?? '' };
}

export function ruleQueryKey(orgId: string, ruleId: string) {
  return ['rule', orgId, ruleId] as const;
}

/** Карточка правила с ETag (getRule) — источник If-Match для изменения. */
export function useRule(orgId: string, ruleId: string) {
  return useQuery({
    queryKey: ruleQueryKey(orgId, ruleId),
    queryFn: () => versioned(api.GET('/organizations/{orgId}/rules/{ruleId}', { params: { path: { orgId, ruleId } } })),
    // Форма изменения держит версию, полученную при открытии; фоновое
    // обновление подменило бы её и поля формы, пока пользователь
    // печатает. Свежая версия — по 412. После закрытия окна карточка
    // удаляется из кэша (gcTime: 0): следующее открытие читает правило
    // заново, а не начинает с заведомо устаревшей версии.
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
  });
}

export function useCreateRule(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (fields: RuleFields) =>
      asRule(await unwrap(api.POST('/organizations/{orgId}/rules', { params: { path: { orgId } }, body: createRequest(fields) }))),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: rulesQueryKey(orgId) });
    },
  });
}

export interface UpdateInput {
  ruleId: string;
  etag: string;
  patch: RuleUpdate;
}

export function useUpdateRule(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ ruleId, etag, patch }: UpdateInput) =>
      versioned(
        api.PATCH('/organizations/{orgId}/rules/{ruleId}', {
          params: { path: { orgId, ruleId }, header: { 'If-Match': etag } },
          body: patch,
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: rulesQueryKey(orgId) });
    },
  });
}

export function useDeleteRule(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (ruleId: string) =>
      unwrap(api.DELETE('/organizations/{orgId}/rules/{ruleId}', { params: { path: { orgId, ruleId } } })),
    // Удалённого правила уже нет и при ответе 404 (удалено раньше, в
    // другой вкладке): перечень обновляется в обоих случаях. Открытые
    // тревоги правила сервер закрывает (ruleDeleted, R0.7.3).
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: rulesQueryKey(orgId) });
      void queryClient.invalidateQueries({ queryKey: ['alerts', orgId] });
    },
  });
}
