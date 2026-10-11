// Форма порогового правила: создание и изменение (US-501, FR-21, FR-21a).
//
// Поля контракта ThresholdRuleCommon с подписями для человека:
// гистерезис — «значение возврата», for_duration — «выдержка до
// срабатывания», repeat_interval — «напоминать каждые … мин». Пустое поле
// — значение по умолчанию; какое именно, показывает подсказка в поле.
import { Button, Checkbox, Fieldset, Group, NativeSelect, Stack, TextInput } from '@mantine/core';
import { useState, type SubmitEvent } from 'react';
import { inputNumber, parseNumber } from '../format.ts';
import { METRICS, type Metric } from '../history.ts';
import {
  DEFAULT_FOR_DURATION_SEC,
  DEFAULT_REPEAT_INTERVAL_SEC,
  MIN_REPEAT_INTERVAL_SEC,
  OPERATORS,
  SEVERITIES,
  SUGGESTED_THRESHOLDS,
  defaultHysteresis,
  formatMetricValue,
  parseRuleForm,
  type Operator,
  type RuleFieldErrors,
  type RuleFields,
  type RuleFormValues,
  type Severity,
} from '../rules.ts';

export interface DeviceOption {
  value: string;
  label: string;
}

interface RuleFormProps {
  initial: RuleFormValues;
  mode: 'create' | 'edit';
  /**
   * Выбор устройства для нового правила (страница правил). Без него
   * устройство задано заранее (страница устройства) и поля нет.
   */
  devices?: DeviceOption[];
  /** Нарушения по полям из ответа 422 (fieldErrors). */
  serverErrors: Record<string, string>;
  pending: boolean;
  onSubmit: (fields: RuleFields) => void;
  onCancel: () => void;
}

const METRIC_OPTIONS = (Object.keys(METRICS) as Metric[]).map((value) => {
  const { label, unit } = METRICS[value];
  return { value, label: unit === '' ? label : `${label}, ${unit}` };
});

const OPERATOR_OPTIONS = (Object.keys(OPERATORS) as Operator[]).map((value) => ({
  value,
  label: `${OPERATORS[value].label} (${OPERATORS[value].sign})`,
}));

const SEVERITY_OPTIONS = (Object.keys(SEVERITIES) as Severity[]).map((value) => ({
  value,
  label: SEVERITIES[value].label,
}));

export function RuleForm({ initial, mode, devices, serverErrors, pending, onSubmit, onCancel }: RuleFormProps) {
  const [values, setValues] = useState(initial);
  const [errors, setErrors] = useState<RuleFieldErrors>({});
  const set = (patch: Partial<RuleFormValues>) => {
    setValues((v) => ({ ...v, ...patch }));
  };
  const error = (field: keyof RuleFields) => errors[field] ?? serverErrors[field];

  // Смена показателя в новом правиле: если порог не меняли (он равен
  // предложенному для прежнего показателя), предлагается порог нового —
  // 1000 ppm для температуры бессмысленны.
  const changeMetric = (metric: Metric) => {
    const untouched = values.value === '' || values.value === inputNumber(SUGGESTED_THRESHOLDS[values.metric]);
    set(untouched ? { metric, value: inputNumber(SUGGESTED_THRESHOLDS[metric]) } : { metric });
  };

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const parsed = parseRuleForm(values);
    setErrors(parsed.errors);
    if (parsed.fields) onSubmit(parsed.fields);
  };

  // Подсказка значения возврата — умолчание для текущих условия и порога.
  const value = parseNumber(values.value);
  const hysteresisHint =
    value === undefined
      ? 'по умолчанию — 5 % от порога'
      : `по умолчанию ${formatMetricValue(values.metric, defaultHysteresis(values.operator, value))}`;
  const unit = METRICS[values.metric].unit;

  return (
    <form onSubmit={submit} noValidate>
      <Stack gap="sm">
        {mode === 'create' && devices && (
          <NativeSelect
            label="Устройство"
            data={[{ value: '', label: 'Выберите устройство' }, ...devices]}
            value={values.deviceId}
            onChange={(event) => {
              set({ deviceId: event.currentTarget.value });
            }}
            error={error('deviceId')}
          />
        )}
        <NativeSelect
          label="Показатель"
          data={METRIC_OPTIONS}
          value={values.metric}
          onChange={(event) => {
            changeMetric(event.currentTarget.value as Metric);
          }}
          // Показатель правила не изменяется (его нет в ThresholdRuleUpdate):
          // правило по другому показателю — новое правило.
          disabled={mode === 'edit'}
          description={mode === 'edit' ? 'Не изменяется: для другого показателя создайте новое правило' : undefined}
          error={error('metric')}
        />
        <Group grow align="flex-start">
          <NativeSelect
            label="Условие"
            data={OPERATOR_OPTIONS}
            value={values.operator}
            onChange={(event) => {
              set({ operator: event.currentTarget.value as Operator });
            }}
            error={error('operator')}
          />
          <TextInput
            label="Порог"
            inputMode="decimal"
            value={values.value}
            onChange={(event) => {
              set({ value: event.currentTarget.value });
            }}
            rightSection={unit}
            rightSectionWidth={unit === '' ? undefined : 48}
            error={error('value')}
          />
        </Group>
        <NativeSelect
          label="Критичность"
          data={SEVERITY_OPTIONS}
          value={values.severity}
          onChange={(event) => {
            set({ severity: event.currentTarget.value as Severity });
          }}
          error={error('severity')}
        />
        <Fieldset legend="Срабатывание, закрытие и напоминания" variant="filled">
          <Stack gap="sm">
            <TextInput
              label="Значение возврата (гистерезис)"
              description="Тревога закроется, когда показатель вернётся за это значение и продержится там не меньше выдержки. Запас между порогом и возвратом не даёт тревоге открываться и закрываться у самого порога. Пусто — 5 % от порога в сторону нормы."
              inputMode="decimal"
              placeholder={hysteresisHint}
              value={values.hysteresis}
              onChange={(event) => {
                set({ hysteresis: event.currentTarget.value });
              }}
              rightSection={unit}
              rightSectionWidth={unit === '' ? undefined : 48}
              error={error('hysteresisValue')}
            />
            <TextInput
              label="Выдержка до срабатывания, с"
              description="Сколько секунд нарушение должно длиться без перерыва, прежде чем откроется тревога; столько же должна продержаться норма для её закрытия. 0 — тревога по первому же показанию."
              inputMode="numeric"
              placeholder={`по умолчанию ${DEFAULT_FOR_DURATION_SEC}`}
              value={values.forDuration}
              onChange={(event) => {
                set({ forDuration: event.currentTarget.value });
              }}
              error={error('forDurationSec')}
            />
            <TextInput
              label="Напоминать каждые, мин"
              description={`Повторное оповещение, пока тревогу никто не подтвердил. Не меньше ${MIN_REPEAT_INTERVAL_SEC / 60} мин; 0 — не напоминать.`}
              inputMode="decimal"
              placeholder={`по умолчанию ${DEFAULT_REPEAT_INTERVAL_SEC / 60}`}
              value={values.repeatMinutes}
              onChange={(event) => {
                set({ repeatMinutes: event.currentTarget.value });
              }}
              error={error('repeatIntervalSec')}
            />
          </Stack>
        </Fieldset>
        {mode === 'edit' && (
          <Checkbox
            label="Правило включено"
            description="Выключенное правило сохраняется, но тревог не создаёт"
            checked={values.enabled}
            onChange={(event) => {
              set({ enabled: event.currentTarget.checked });
            }}
          />
        )}
        <Group justify="flex-end">
          <Button variant="default" onClick={onCancel}>
            Отмена
          </Button>
          <Button type="submit" loading={pending}>
            Сохранить
          </Button>
        </Group>
      </Stack>
    </form>
  );
}
