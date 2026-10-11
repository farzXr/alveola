// Регистрация сервис-воркера (R0.9.7). Воркер собирается только при
// сборке (pwa.ts): в dev-сервере Vite файла /sw.js нет, и регистрация
// там не выполняется — push проверяется на собранном приложении
// (vite preview, раздел 6 задачи R0.9.7).

/** Адрес воркера и его область действия — весь источник. */
export const SW_URL = '/sw.js';

export function registerServiceWorker(): void {
  if (!import.meta.env.PROD || !('serviceWorker' in navigator)) return;
  // После загрузки страницы: установка воркера скачивает все файлы
  // сборки и не должна отнимать сеть у первой отрисовки.
  window.addEventListener('load', () => {
    navigator.serviceWorker.register(SW_URL, { scope: '/' }).catch((error: unknown) => {
      // Без воркера приложение работает, только без установки и push.
      console.error('сервис-воркер не зарегистрирован', error);
    });
  });
}
