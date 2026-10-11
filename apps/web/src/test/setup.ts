// Общая подготовка тестов vitest (vite.config.ts, test.setupFiles).
import '@testing-library/jest-dom/vitest';
import { cleanup } from '@testing-library/react';
import { afterEach } from 'vitest';

// Без globals: true Testing Library не очищает DOM сама.
afterEach(() => {
  cleanup();
});

// Заглушки окружения браузера — только в тестах с jsdom: тесты
// сервис-воркера (src/sw, R0.9.7) идут в окружении node, где window нет.
if (typeof window !== 'undefined') {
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

  // jsdom не рисует на canvas: getContext возвращает null (с сообщением «Not
  // implemented»), а uPlot (R0.9.4) обращается к контексту при создании
  // графика. Заглушка принимает любые вызовы и присваивания и ничего не
  // рисует; measureText отдаёт ширину, по которой uPlot размещает подписи
  // осей. Проверяются настройки и данные графика, а не пиксели.
  function fakeContext(canvas: HTMLCanvasElement): CanvasRenderingContext2D {
    const state: Record<PropertyKey, unknown> = { canvas };
    return new Proxy(state, {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (prop === 'measureText') return (text: string) => ({ width: text.length * 6 });
        return () => undefined;
      },
      set(target, prop, value) {
        target[prop] = value;
        return true;
      },
    }) as unknown as CanvasRenderingContext2D;
  }

  // Path2D (контур линии ряда в uPlot) в jsdom тоже нет: конструктор
  // возвращает объект, принимающий любые вызовы.
  function Path2DStub(): object {
    return new Proxy({}, { get: () => () => undefined });
  }
  Object.defineProperty(window, 'Path2D', { writable: true, value: Path2DStub });

  Object.defineProperty(HTMLCanvasElement.prototype, 'getContext', {
    writable: true,
    value(this: HTMLCanvasElement) {
      return fakeContext(this);
    },
  });
}
