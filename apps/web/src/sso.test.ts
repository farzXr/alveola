import { afterEach, describe, expect, it } from 'vitest';
import { SSO_ALIAS_KEY, parseDomains, parseSsoAlias, rememberSsoAlias, rememberedSsoAlias } from './sso.ts';

const ALIAS = 'sso-0192f0c8-0000-7000-8000-000000000001';

afterEach(() => {
  localStorage.clear();
});

describe('parseSsoAlias', () => {
  it.each([
    [ALIAS, ALIAS],
    [`  ${ALIAS} `, ALIAS],
    [`https://app.alveola.ru/login?sso=${ALIAS}`, ALIAS],
    ['https://app.alveola.ru/login', undefined],
    ['sso-not-a-uuid', undefined],
    ['corp', undefined],
    ['', undefined],
  ])('%s → %s', (input, alias) => {
    expect(parseSsoAlias(input)).toBe(alias);
  });
});

describe('запоминание провайдера', () => {
  it('хранит только псевдоним провайдера', () => {
    rememberSsoAlias(ALIAS);
    expect(rememberedSsoAlias()).toBe(ALIAS);
    localStorage.setItem(SSO_ALIAS_KEY, 'javascript:alert(1)');
    expect(rememberedSsoAlias()).toBeUndefined();
    rememberSsoAlias(undefined);
    expect(localStorage.getItem(SSO_ALIAS_KEY)).toBeNull();
  });
});

describe('parseDomains', () => {
  it('запятые, пробелы и регистр', () => {
    expect(parseDomains(' School42.ru, corp.example ;x.ru  ')).toEqual(['school42.ru', 'corp.example', 'x.ru']);
  });
});
