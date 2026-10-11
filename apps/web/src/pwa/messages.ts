// Сообщения сервис-воркера странице (R0.9.7): код подтверждения подписки,
// переход по щелчку на оповещении и смена подписки браузером (R1.6.6).
// Обработчик подключает макет приложения (AppLayout) — сообщения
// принимаются на любом экране организации.
import { useEffect } from 'react';
import { useNavigate } from 'react-router';
import type { ClientMessage } from '../sw/logic.ts';
import { useVerifyChannel } from './push.ts';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

/** Сообщение воркера; чужое или испорченное — undefined. */
export function parseClientMessage(data: unknown): ClientMessage | undefined {
  if (!isRecord(data)) return undefined;
  if (data.type === 'channel_verification' && typeof data.channelId === 'string' && typeof data.code === 'string') {
    return { type: 'channel_verification', channelId: data.channelId, code: data.code };
  }
  // Переход — только по пути своего источника.
  if (data.type === 'navigate' && typeof data.url === 'string' && /^\/(?![/\\])/.test(data.url)) {
    return { type: 'navigate', url: data.url };
  }
  if (data.type === 'push_subscription_changed') return { type: 'push_subscription_changed' };
  return undefined;
}

/**
 * Принимает сообщения воркера: код подтверждения — verifyContactChannel
 * (итог показывает экран каналов), переход — маршрутизатор приложения,
 * смена подписки браузером — повторная проверка перерегистрации
 * (onSubscriptionChange, R1.6.6).
 * Без поддержки сервис-воркеров (jsdom в тестах, старые браузеры) —
 * ничего не делает.
 */
export function useServiceWorkerMessages(orgId: string, onSubscriptionChange?: () => void): void {
  const navigate = useNavigate();
  const verify = useVerifyChannel(orgId);
  const { mutate } = verify;

  useEffect(() => {
    if (!('serviceWorker' in navigator)) return;
    const container = navigator.serviceWorker;
    const onMessage = (event: MessageEvent<unknown>) => {
      const message = parseClientMessage(event.data);
      if (message?.type === 'channel_verification') mutate({ channelId: message.channelId, code: message.code });
      if (message?.type === 'navigate') void navigate(message.url);
      if (message?.type === 'push_subscription_changed') onSubscriptionChange?.();
    };
    container.addEventListener('message', onMessage);
    // С addEventListener (в отличие от onmessage) очередь сообщений
    // воркера включается только явно.
    container.startMessages();
    return () => {
      container.removeEventListener('message', onMessage);
    };
  }, [mutate, navigate, onSubscriptionChange]);
}
