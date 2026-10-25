// Обработка push в запущенном приложении (R2.7.3), без интерфейса:
//   - канал уведомлений Android alerts и показ уведомлений на переднем
//     плане (PushService.prepare);
//   - код подтверждения из сообщения (channel_verification) —
//     verifyContactChannel, перечень каналов перечитывается;
//   - новый токен провайдера — канал с новым токеном, прежний удаляется;
//   - уведомление о тревоге, по которому открыто или запущено приложение,
//     — карточка тревоги (FR-27a: «по нажатию — к тревоге»).
import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import { useNavigation } from '../navigation.tsx';
import { useServices } from '../services.tsx';
import { pushQueryKeys } from './PushSection.tsx';
import { alertFromData, rotateToken, verifyFromMessage } from './registration.ts';

export function PushListener({ orgId }: { orgId: string }) {
  const { api, push } = useServices();
  const queryClient = useQueryClient();
  // Навигация меняется с каждым переходом; подписки на события провайдеров
  // от неё не зависят — переход берётся из ссылки.
  const nav = useNavigation();
  const navRef = useRef(nav);
  useEffect(() => {
    navRef.current = nav;
  }, [nav]);

  useEffect(() => {
    const refresh = () => {
      void queryClient.invalidateQueries({ queryKey: pushQueryKeys.channels(orgId) });
      void queryClient.invalidateQueries({ queryKey: pushQueryKeys.device(orgId) });
    };
    const openAlert = (alertId: string | undefined) => {
      if (alertId !== undefined) navRef.current.open({ name: 'alert', alertId });
    };
    void push.prepare().catch(() => undefined);
    const offs = push.transports.flatMap((t) => [
      t.onMessage((data) => {
        // Отказ подтверждения (код просрочен) показывает раздел профиля
        // по состоянию канала; здесь — без всплывающих ошибок.
        void verifyFromMessage(api, orgId, data)
          .then((c) => {
            if (c !== undefined) refresh();
          })
          .catch(() => undefined);
      }),
      t.onToken((token) => {
        void rotateToken(api, push.storage, orgId, t.provider, token)
          .then((changed) => {
            if (changed) refresh();
          })
          .catch(() => undefined);
      }),
      t.onOpen((data) => {
        openAlert(alertFromData(data));
      }),
    ]);
    for (const t of push.transports) {
      void t
        .launchData()
        .then((data) => {
          openAlert(alertFromData(data));
        })
        .catch(() => undefined);
    }
    return () => {
      for (const off of offs) off();
    };
  }, [api, push, orgId, queryClient]);

  return null;
}
