// Сборка и dev-сервер веб-клиента; здесь же конфигурация тестов vitest.
import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [react()],
  server: {
    // Порт закреплён (00-conventions.md, раздел 3.4): занятый порт —
    // ошибка запуска, а не молчаливый переход на 5174.
    port: 5173,
    strictPort: true,
    // Клиент обращается к API только на своём источнике (/api/v1, BFF),
    // поэтому CORS не нужен ни в эксплуатации, ни здесь: dev-сервер
    // проксирует /api на приложение (make run, порт 8000), и кука сессии
    // для браузера принадлежит localhost:5173.
    proxy: {
      '/api': 'http://localhost:8000',
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
  },
});
