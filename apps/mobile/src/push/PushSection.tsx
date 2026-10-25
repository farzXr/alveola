// Раздел профиля «Push-уведомления на этом телефоне» (R2.7.3; US-606,
// FR-27a, NFR-COMPL-2, NFR-COMPL-3).
//
// Включение — после предупреждения о трансграничной передаче
// (crossBorderNotice из getPushConfig) и явного согласия; затем
// разрешение Android на уведомления, токен провайдера (RuStore Push, при
// его отсутствии — FCM) и канал PUSH. Подтверждение — автоматически, кодом
// из сообщения push (PushListener). Пока владелец не включил push в
// организации (EN-R2.7c), кнопки нет: сервер отклонил бы подписку (409).
import { unwrap } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useState, type ReactNode } from 'react';
import { Modal, ScrollView, StyleSheet, Text, View } from 'react-native';
import { Badge, Button, errorText } from '../components.tsx';
import { useServices } from '../services.tsx';
import { colors, space } from '../theme.ts';
import {
  chooseTransport,
  disablePush,
  enablePush,
  fetchPushConfig,
  loadDevice,
  saveDevice,
  type ContactChannel,
  type PushDevice,
} from './registration.ts';

export const pushQueryKeys = {
  config: (orgId: string) => ['pushConfig', orgId] as const,
  channels: (orgId: string) => ['channels', orgId] as const,
  device: (orgId: string) => ['pushDevice', orgId] as const,
  transport: (orgId: string) => ['pushTransport', orgId] as const,
};

const PROVIDER_LABEL = { rustore: 'RuStore', fcm: 'Google (FCM)' } as const;

class PermissionDenied extends Error {}

function Section({ children }: { children: ReactNode }) {
  return (
    <View style={styles.section}>
      <Text style={styles.title}>Push-уведомления на этом телефоне</Text>
      {children}
    </View>
  );
}

export function PushSection({ orgId, isOwner }: { orgId: string; isOwner: boolean }) {
  const { api, push } = useServices();
  const queryClient = useQueryClient();
  const [consent, setConsent] = useState(false);

  const config = useQuery({ queryKey: pushQueryKeys.config(orgId), queryFn: () => fetchPushConfig(api, orgId) });
  const channels = useQuery({
    queryKey: pushQueryKeys.channels(orgId),
    queryFn: async () =>
      (await unwrap(api.GET('/organizations/{orgId}/notifications/channels', { params: { path: { orgId } } }))).items,
  });
  const device = useQuery({
    queryKey: pushQueryKeys.device(orgId),
    queryFn: async () => (await loadDevice(push.storage, orgId)) ?? null,
  });
  const transport = useQuery({
    queryKey: pushQueryKeys.transport(orgId),
    queryFn: async () => (await chooseTransport(config.data?.providers ?? [], push.transports)) ?? null,
    enabled: config.isSuccess,
  });

  const stored = device.data ?? undefined;
  const channel: ContactChannel | undefined =
    stored === undefined ? undefined : channels.data?.find((c) => c.id === stored.channelId);
  const orphaned = stored !== undefined && channels.isSuccess && channel === undefined;
  useEffect(() => {
    if (!orphaned) return;
    // Канала нет: отозван (владелец выключил push, провайдер сообщил, что
    // токен удалён) либо удалён в веб-клиенте — телефон не подключён.
    void saveDevice(push.storage, undefined).then(() =>
      queryClient.invalidateQueries({ queryKey: pushQueryKeys.device(orgId) }),
    );
  }, [orphaned, push.storage, queryClient, orgId]);

  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: pushQueryKeys.channels(orgId) });
    await queryClient.invalidateQueries({ queryKey: pushQueryKeys.device(orgId) });
  };
  const enable = useMutation({
    mutationFn: async (consentVersion: string) => {
      const t = transport.data;
      if (t === null || t === undefined) throw new Error('Провайдер push недоступен');
      if (!(await push.requestPermission())) throw new PermissionDenied();
      return enablePush(api, push.storage, orgId, t, consentVersion);
    },
    onSettled: refresh,
  });
  const disable = useMutation({
    mutationFn: (d: PushDevice) => disablePush(api, push.storage, d),
    onSettled: refresh,
  });

  if (config.isPending || channels.isPending || device.isPending) {
    return (
      <Section>
        <Text style={styles.muted}>Проверка…</Text>
      </Section>
    );
  }
  if (config.isError || channels.isError) {
    return (
      <Section>
        <Text accessibilityRole="alert" style={styles.error}>
          {errorText(config.error ?? channels.error)}
        </Text>
      </Section>
    );
  }

  const { crossBorderNotice, organizationEnabled } = config.data;

  return (
    <Section>
      {channel !== undefined && stored !== undefined ? (
        <>
          {channel.verificationStatus === 'verified' ? (
            <View style={styles.row}>
              <Badge label="Включены" color={colors.success} />
              <Text style={styles.text}>Оповещения о тревогах приходят на этот телефон ({channel.maskedAddress}).</Text>
            </View>
          ) : (
            <>
              <Text style={styles.text}>
                Ожидаем подтверждения от {PROVIDER_LABEL[stored.provider]}. Обычно это несколько секунд; не закрывайте
                приложение.
              </Text>
              <Button
                title="Отправить код ещё раз"
                variant="secondary"
                disabled={enable.isPending}
                onPress={() => {
                  enable.mutate(stored.consentVersion);
                }}
              />
            </>
          )}
          <Button
            title="Отключить на этом телефоне"
            variant="secondary"
            disabled={disable.isPending}
            onPress={() => {
              disable.mutate(stored);
            }}
          />
        </>
      ) : !organizationEnabled ? (
        <Text style={styles.muted}>
          Push-уведомления в организации не включены: их включает владелец организации
          {isOwner ? ' — в веб-клиенте, раздел «Организация»' : ''}. Оповещения приходят на электронную почту.
        </Text>
      ) : transport.isPending ? (
        <Text style={styles.muted}>Проверка…</Text>
      ) : transport.data === null || transport.data === undefined ? (
        <Text style={styles.muted}>
          На этом телефоне нет службы push, подключённой к Alveola (RuStore или сервисы Google). Оповещения приходят на
          электронную почту.
        </Text>
      ) : (
        <>
          <Text style={styles.text}>
            Оповещения о тревогах будут приходить на этот телефон через {PROVIDER_LABEL[transport.data.provider]}, даже
            когда приложение закрыто. Электронная почта остаётся основным каналом.
          </Text>
          <Button
            title="Включить уведомления"
            onPress={() => {
              setConsent(true);
            }}
          />
        </>
      )}
      {enable.isError && (
        <Text accessibilityRole="alert" style={styles.error}>
          {enable.error instanceof PermissionDenied
            ? 'Уведомления для Alveola запрещены. Разрешите их в настройках Android (Приложения → Alveola → Уведомления) и включите снова.'
            : errorText(enable.error)}
        </Text>
      )}
      {disable.isError && (
        <Text accessibilityRole="alert" style={styles.error}>
          {errorText(disable.error)}
        </Text>
      )}
      <Modal
        visible={consent}
        animationType="slide"
        onRequestClose={() => {
          setConsent(false);
        }}
      >
        <ScrollView contentContainerStyle={styles.modal}>
          <Text style={styles.title}>Передача данных за пределы России</Text>
          <Text style={styles.text}>{crossBorderNotice.text}</Text>
          <Text style={styles.muted}>
            Версия предупреждения: {crossBorderNotice.version}. Согласие сохраняется вместе с подпиской этого телефона.
          </Text>
          <Button
            title="Принимаю, включить"
            disabled={enable.isPending}
            onPress={() => {
              setConsent(false);
              enable.mutate(crossBorderNotice.version);
            }}
          />
          <Button
            title="Отмена"
            variant="secondary"
            onPress={() => {
              setConsent(false);
            }}
          />
        </ScrollView>
      </Modal>
    </Section>
  );
}

const styles = StyleSheet.create({
  section: {
    marginVertical: space.lg,
    padding: space.md,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: colors.border,
    borderRadius: 8,
    backgroundColor: colors.surface,
    gap: space.sm,
  },
  title: { fontSize: 17, fontWeight: '600', color: colors.text, marginBottom: space.xs },
  text: { fontSize: 15, color: colors.text },
  muted: { fontSize: 14, color: colors.muted },
  error: { fontSize: 14, color: colors.danger },
  row: { flexDirection: 'row', alignItems: 'center', gap: space.sm, flexWrap: 'wrap' },
  modal: { padding: space.xl, gap: space.md },
});
