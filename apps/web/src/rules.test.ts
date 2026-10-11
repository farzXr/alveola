import { describe, expect, it } from 'vitest';
import {
  createRequest,
  defaultHysteresis,
  newRuleForm,
  parseRuleForm,
  ruleChanges,
  ruleCondition,
  ruleFields,
  ruleForm,
  updateRequest,
  type RuleFormValues,
  type ThresholdRule,
} from './rules.ts';

const DEVICE_ID = '0192f0c8-0000-7000-8000-0000000000a1';

const rule: ThresholdRule = {
  id: '0192f0c8-0000-7000-8000-0000000000r1',
  scope: 'device',
  deviceId: DEVICE_ID,
  metric: 'co2Ppm',
  operator: 'gt',
  value: 1000,
  hysteresisValue: null,
  forDurationSec: 60,
  repeatIntervalSec: 900,
  severity: 'warning',
  enabled: true,
  effectiveSiteId: null,
  createdAt: '2026-10-04T10:00:00Z',
};

function form(patch: Partial<RuleFormValues>): RuleFormValues {
  return { ...newRuleForm(DEVICE_ID), ...patch };
}

describe('defaultHysteresis', () => {
  it('сдвигает порог на 5 % от его модуля в сторону нормы', () => {
    expect(defaultHysteresis('gt', 1000)).toBe(950);
    expect(defaultHysteresis('gte', 1000)).toBe(950);
    expect(defaultHysteresis('lt', 20)).toBe(21);
    expect(defaultHysteresis('lte', -10)).toBe(-9.5);
  });
});

describe('ruleCondition', () => {
  it('показатель, знак и порог с единицей', () => {
    expect(ruleCondition(rule).replace(/\s/g, ' ')).toBe('CO₂ > 1 000 ppm');
    expect(ruleCondition({ metric: 'temperatureC', operator: 'lte', value: 22.5 })).toBe('Температура ≤ 22,5 °C');
    expect(ruleCondition({ metric: 'aqi', operator: 'gte', value: 100 })).toBe('Индекс ≥ 100');
  });
});

describe('parseRuleForm', () => {
  it('новое правило по умолчанию — CO₂ > 1000, прочее — значения сервера по умолчанию (null)', () => {
    const { fields, errors } = parseRuleForm(newRuleForm(DEVICE_ID));
    expect(errors).toEqual({});
    expect(fields && createRequest(fields)).toEqual({
      scope: 'device',
      deviceId: DEVICE_ID,
      metric: 'co2Ppm',
      operator: 'gt',
      value: 1000,
      hysteresisValue: null,
      forDurationSec: null,
      repeatIntervalSec: null,
      severity: 'warning',
    });
  });

  it('принимает десятичную запятую и переводит минуты напоминания в секунды', () => {
    const { fields } = parseRuleForm(
      form({ metric: 'temperatureC', value: '26,5', hysteresis: '25,5', forDuration: '0', repeatMinutes: '5' }),
    );
    expect(fields).toMatchObject({ value: 26.5, hysteresisValue: 25.5, forDurationSec: 0, repeatIntervalSec: 300 });
  });

  it('0 минут — напоминания отключены', () => {
    expect(parseRuleForm(form({ repeatMinutes: '0' })).fields?.repeatIntervalSec).toBe(0);
  });

  it.each<[string, Partial<RuleFormValues>, string]>([
    ['порог не число', { value: 'много' }, 'value'],
    ['порог пуст', { value: '' }, 'value'],
    ['возврат выше порога для «выше»', { operator: 'gt', value: '1000', hysteresis: '1001' }, 'hysteresisValue'],
    ['возврат ниже порога для «ниже»', { operator: 'lte', value: '18', hysteresis: '17' }, 'hysteresisValue'],
    ['выдержка дробная', { forDuration: '1,5' }, 'forDurationSec'],
    ['выдержка больше суток', { forDuration: '86401' }, 'forDurationSec'],
    ['напоминание чаще 5 мин', { repeatMinutes: '4' }, 'repeatIntervalSec'],
    ['напоминание отрицательное', { repeatMinutes: '-5' }, 'repeatIntervalSec'],
    ['устройство не выбрано', { deviceId: '' }, 'deviceId'],
  ])('%s → ошибка поля', (_name, patch, field) => {
    const { fields, errors } = parseRuleForm(form(patch));
    expect(fields).toBeUndefined();
    expect(Object.keys(errors)).toEqual([field]);
  });

  it('возврат ровно на пороге допустим (ноль — не «не задано»)', () => {
    expect(parseRuleForm(form({ value: '0', hysteresis: '0', metric: 'temperatureC', operator: 'lt' })).errors).toEqual({});
  });
});

describe('updateRequest', () => {
  it('нетронутая форма правила — пустое изменение', () => {
    const { fields } = parseRuleForm(ruleForm(rule));
    expect(fields && updateRequest(ruleFields(rule), fields)).toEqual({});
  });

  it('нецелые минуты из API не теряются: 450 с ↔ «7,5» мин', () => {
    const odd: ThresholdRule = { ...rule, repeatIntervalSec: 450, hysteresisValue: 940.5 };
    expect(ruleForm(odd)).toMatchObject({ repeatMinutes: '7,5', hysteresis: '940,5' });
    const { fields } = parseRuleForm(ruleForm(odd));
    expect(fields && updateRequest(ruleFields(odd), fields)).toEqual({});
  });

  it('только изменённые поля; очищенное поле — null (вернуть значение по умолчанию)', () => {
    const custom: ThresholdRule = { ...rule, hysteresisValue: 900, forDurationSec: 120 };
    const { fields } = parseRuleForm({
      ...ruleForm(custom),
      value: '1200',
      hysteresis: '',
      forDuration: '',
      severity: 'critical',
      enabled: false,
    });
    expect(fields && updateRequest(ruleFields(custom), fields)).toEqual({
      value: 1200,
      hysteresisValue: null,
      forDurationSec: null,
      severity: 'critical',
      enabled: false,
    });
  });
});

describe('ruleChanges', () => {
  it('перечисляет изменения чужой версии правила', () => {
    const after: ThresholdRule = { ...rule, value: 1200, repeatIntervalSec: 0, enabled: false };
    expect(ruleChanges(rule, after).map((c) => c.replace(/\s/g, ' '))).toEqual([
      'условие: CO₂ > 1 000 ppm → CO₂ > 1 200 ppm',
      'напоминания: каждые 15 мин → не напоминать',
      'правило выключено',
    ]);
    expect(ruleChanges(rule, rule)).toEqual([]);
  });
});
