// Сборка и dev-сервер веб-клиента; здесь же конфигурация тестов vitest.
import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';
import { serviceWorker } from './pwa.ts';

export default defineConfig({
  // serviceWorker — dist/sw.js со списком предзагрузки этой сборки (R0.9.7).
  plugins: [react(), serviceWorker()],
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
  build: {
    rolldownOptions: {
      output: {
        // Библиотеки (React, Mantine, react-router, TanStack Query) — в
        // отдельном файле: они меняются редко, и после выпуска новой
        // версии приложения браузер берёт их из кэша, загружая заново
        // только код экранов. Заодно ни один файл не превышает порога
        // предупреждения Vite в 500 кБ. uPlot — своя группа с большим
        // приоритетом: его импортирует только лениво загружаемая страница
        // устройства (R0.9.4), и в общем файле библиотек он грузился бы
        // на каждом экране.
        //
        // В vendor — только библиотеки, нужные при старте (тег $initial:
        // модуль статически импортирован входом или его зависимостями).
        // Компоненты Mantine, которые используют лишь лениво загружаемые
        // экраны (Modal, NativeSelect, Checkbox — R0.9.5), уходят в общие
        // файлы этих экранов: без тега vendor собирал бы все библиотеки
        // всех экранов, рос с каждым экраном и превысил 500 кБ.
        codeSplitting: {
          groups: [
            { name: 'uplot', test: /node_modules[\\/]uplot[\\/]/, priority: 2 },
            { name: 'vendor', test: /node_modules/, tags: ['$initial'], priority: 1 },
          ],
        },
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
    // Время в интерфейсе — в часовом поясе браузера (src/format.ts); тесты
    // проверяют отформатированные значения и не должны зависеть от пояса
    // машины, на которой запущены.
    env: { TZ: 'UTC' },
  },
});
