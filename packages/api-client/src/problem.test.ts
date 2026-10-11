import { describe, expect, it } from 'vitest';
import { ApiError, fieldErrors, type ValidationProblem } from './index.ts';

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
