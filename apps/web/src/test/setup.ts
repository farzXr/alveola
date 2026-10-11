// Общая подготовка тестов vitest (vite.config.ts, test.setupFiles).
import '@testing-library/jest-dom/vitest';
import { cleanup } from '@testing-library/react';
import { afterEach } from 'vitest';

// Без globals: true Testing Library не очищает DOM сама.
afterEach(() => {
  cleanup();
});

// jsdom не реализует matchMedia и ResizeObserver, а Mantine обращается к
// ним при отрисовке (адаптивные свойства, AppShell).
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: (query: string): MediaQueryList => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    addListener: () => undefined,
    removeListener: () => undefined,
    dispatchEvent: () => false,
  }),
});

class ResizeObserverStub {
  observe(): void {}
  unobserve(): void {}
  disconnect(): void {}
}
window.ResizeObserver = ResizeObserverStub;
