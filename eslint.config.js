// ESLint для всего монорепозитория клиента (make web-lint). Одна
// конфигурация в корне: правила для apps/ и packages/ одинаковы, и
// запуск один — eslint . из корня.
import js from '@eslint/js';
import reactHooks from 'eslint-plugin-react-hooks';
import reactRefresh from 'eslint-plugin-react-refresh';
import { defineConfig, globalIgnores } from 'eslint/config';
import globals from 'globals';
import tseslint from 'typescript-eslint';

export default defineConfig([
  // Порождённый код не правится вручную, и замечания к нему бесполезны;
  // docs/ и Go-часть репозитория к клиенту не относятся.
  globalIgnores(['**/dist/', '**/*.gen.ts', 'docs/', 'api/', 'gen/', 'internal/', 'cmd/', 'migrations/', 'deploy/']),
  {
    files: ['apps/**/*.{ts,tsx}', 'packages/**/*.{ts,tsx}'],
    extends: [js.configs.recommended, tseslint.configs.strictTypeChecked],
    languageOptions: {
      parserOptions: {
        // Правила с информацией о типах (no-floating-promises и др.)
        // берут tsconfig.json ближайшего пакета.
        projectService: true,
        tsconfigRootDir: import.meta.dirname,
      },
    },
    rules: {
      // Числа в шаблонных строках сообщений об ошибках допустимы.
      '@typescript-eslint/restrict-template-expressions': ['error', { allowNumber: true }],
    },
  },
  {
    // В тесте «значение есть» — уже проверенное условие: если его нет,
    // тест падает, а лишние проверки на undefined только шумят.
    files: ['**/*.test.{ts,tsx}'],
    rules: {
      '@typescript-eslint/no-non-null-assertion': 'off',
    },
  },
  {
    files: ['apps/web/**/*.{ts,tsx}'],
    extends: [reactHooks.configs.flat['recommended-latest'], reactRefresh.configs.vite],
    languageOptions: {
      globals: globals.browser,
    },
  },
]);
