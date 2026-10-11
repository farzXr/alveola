import { describe, expect, it } from 'vitest';
import {
  ApiError,
  blockingReferencesOf,
  fieldErrors,
  quotaOf,
  type QuotaProblem,
  type SiteDeleteConflict,
  type ValidationProblem,
} from './index.ts';

const validation: ValidationProblem = {
  type: 'https://api.alveola.ru/problems/validation-failed',
  title: 'Ошибка валидации',
  status: 422,
  errors: [
    { pointer: '/ownerEmail', detail: 'адрес владельца должен совпадать с адресом учётной записи' },
    { pointer: '/thresholds/0/value', detail: 'вне диапазона', code: 'out-of-range' },
    { pointer: '/ownerEmail', detail: 'второе нарушение того же поля' },
  ],
};

describe('fieldErrors', () => {
  it('раскладывает нарушения 422 по полям', () => {
    expect(fieldErrors(new ApiError(422, validation))).toEqual({
      ownerEmail: 'адрес владельца должен совпадать с адресом учётной записи',
      'thresholds/0/value': 'вне диапазона',
    });
  });

  it('для прочих ошибок возвращает пустой объект', () => {
    const conflict = new ApiError(409, {
      type: 'https://api.alveola.ru/problems/conflict',
      title: 'Конфликт состояния',
      status: 409,
    });
    expect(fieldErrors(conflict)).toEqual({});
    expect(fieldErrors(new ApiError(502, undefined))).toEqual({});
    expect(fieldErrors(new TypeError('Failed to fetch'))).toEqual({});
    expect(fieldErrors(null)).toEqual({});
  });

  it('не падает на теле 422 без errors (ответ не по контракту)', () => {
    const broken = new ApiError(422, {
      type: 'https://api.alveola.ru/problems/validation-failed',
      title: 'Ошибка валидации',
      status: 422,
    });
    expect(fieldErrors(broken)).toEqual({});
  });
});

describe('quotaOf', () => {
  it('возвращает исчерпанный предел из ответа 429 quota-exceeded', () => {
    const error = new ApiError(429, {
      type: 'https://api.alveola.ru/problems/quota-exceeded',
      title: 'Исчерпан лимит тарифа',
      status: 429,
      detail: 'Достигнут предел тарифа.',
      quota: { resource: 'rules', current: 10, limit: 10 },
    } as QuotaProblem);
    expect(quotaOf(error)).toEqual({ resource: 'rules', current: 10, limit: 10 });
  });

  it('для 429 rate-limited и прочих ошибок — undefined', () => {
    const limited = new ApiError(429, {
      type: 'https://api.alveola.ru/problems/rate-limited',
      title: 'Слишком много запросов',
      status: 429,
    });
    const broken = new ApiError(429, {
      type: 'https://api.alveola.ru/problems/quota-exceeded',
      title: 'Исчерпан лимит тарифа',
      status: 429,
    });
    expect(quotaOf(limited)).toBeUndefined();
    expect(quotaOf(broken)).toBeUndefined();
    expect(quotaOf(new TypeError('Failed to fetch'))).toBeUndefined();
  });
});

describe('blockingReferencesOf', () => {
  it('возвращает удерживающие площадку ресурсы из ответа 409 site-not-empty', () => {
    const error = new ApiError(409, {
      type: 'https://api.alveola.ru/problems/site-not-empty',
      title: 'Площадка не пуста',
      status: 409,
      detail: 'Открепите устройства и удалите правила площадки.',
      blockingReferences: [
        { resourceType: 'device', resourceId: 'd1' },
        { resourceType: 'rule', resourceId: 'r1' },
      ],
    } as SiteDeleteConflict);
    expect(blockingReferencesOf(error)).toEqual([
      { resourceType: 'device', resourceId: 'd1' },
      { resourceType: 'rule', resourceId: 'r1' },
    ]);
  });

  it('site-not-empty без перечня — пустой перечень; прочие ошибки — undefined', () => {
    const bare = new ApiError(409, {
      type: 'https://api.alveola.ru/problems/site-not-empty',
      title: 'Площадка не пуста',
      status: 409,
    });
    const conflict = new ApiError(409, {
      type: 'https://api.alveola.ru/problems/conflict',
      title: 'Конфликт состояния',
      status: 409,
    });
    expect(blockingReferencesOf(bare)).toEqual([]);
    expect(blockingReferencesOf(conflict)).toBeUndefined();
    expect(blockingReferencesOf(new TypeError('Failed to fetch'))).toBeUndefined();
  });
});
