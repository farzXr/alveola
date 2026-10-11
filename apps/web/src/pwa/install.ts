// Установка на домашний экран (R0.9.7; US-903). Chrome, Edge и Android
// сообщают, что приложение можно установить, событием
// beforeinstallprompt: оно сохраняется, и кнопка «Установить» в шапке
// вызывает системный запрос. Safari (iOS, macOS) события не даёт —
// установка там из меню «Поделиться» → «На экран „Домой“», подсказку
// показывает раздел push (PushSection).
//
// Событие приходит один раз и рано, ещё до отрисовки шапки, поэтому
// слушатель ставится при загрузке модуля, а компоненты подписываются на
// сохранённое значение (useSyncExternalStore).
import { useSyncExternalStore } from 'react';

/** Событие beforeinstallprompt (в lib.dom его нет). */
export interface BeforeInstallPromptEvent extends Event {
  prompt(): Promise<void>;
  readonly userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>;
}

let deferred: BeforeInstallPromptEvent | null = null;
const listeners = new Set<() => void>();

function set(value: BeforeInstallPromptEvent | null): void {
  deferred = value;
  for (const listener of listeners) listener();
}

if (typeof window !== 'undefined') {
  window.addEventListener('beforeinstallprompt', (event) => {
    // Без preventDefault браузер покажет свою мини-панель сам, а событие
    // нельзя будет вызвать позже по кнопке.
    event.preventDefault();
    set(event as BeforeInstallPromptEvent);
  });
  // Установлено (по кнопке или из меню браузера) — кнопка не нужна.
  window.addEventListener('appinstalled', () => {
    set(null);
  });
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Функция установки, если браузер её предлагает; иначе null. */
export function useInstallPrompt(): (() => Promise<void>) | null {
  const event = useSyncExternalStore(subscribe, () => deferred);
  if (event === null) return null;
  return async () => {
    await event.prompt();
    // Событие одноразовое: после ответа пользователя повторно не вызвать.
    await event.userChoice;
    set(null);
  };
}
