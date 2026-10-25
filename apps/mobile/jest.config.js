// Тесты приложения (make web-test → turbo → jest): пресет jest-expo —
// среда React Native с заглушками нативных модулей Expo и преобразованием
// Babel-пресетом Expo. Пакеты рабочего пространства (@alveola/*) —
// исходники TypeScript вне node_modules и преобразуются тем же пресетом.
// Часовой пояс — UTC (скрипт test, TZ=UTC), как у веб-клиента: ожидаемое
// время в тексте экранов не зависит от машины.
/** @type {import('jest').Config} */
module.exports = {
  preset: 'jest-expo',
  setupFilesAfterEnv: ['<rootDir>/src/test/setup.ts'],
  testMatch: ['<rootDir>/src/**/*.test.{ts,tsx}'],
};
