// Свои каналы оповещений (FR-28a; US-611): куда приходят оповещения о
// тревогах — адрес учётной записи и добавленные каналы.
//
// Свои каналы настраивает любой участник (x-required-permission self).
// Адрес учётной записи — гарантированный канал (решение Р-6, BR-12):
// кнопки удаления у него нет. Адреса — только по маске. Над перечнем —
// push-уведомления этого браузера (R0.9.7, PushSection) и настройки:
// каналы и «Не беспокоить» (R1.6.4, PreferencesSection).
import { Alert, Badge, Button, Center, Group, Loader, Paper, Stack, Table, Text, Title } from '@mantine/core';
import {
  VERIFICATION_STATUSES,
  canRemoveChannel,
  channelTitle,
  removeChannelError,
  useContactChannels,
  useRemoveChannel,
} from '../channels.ts';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { PreferencesSection } from '../components/PreferencesSection.tsx';
import { PushSection } from '../components/PushSection.tsx';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { useOrganizationId } from '../session.ts';

export function ChannelsPage() {
  const orgId = useOrganizationId();
  const channels = useContactChannels(orgId);
  const remove = useRemoveChannel(orgId);

  return (
    <Stack>
      <Title order={2}>Мои оповещения</Title>
      <Text size="sm" c="dimmed">
        Адрес электронной почты учётной записи — гарантированный канал: критические тревоги приходят на него, если
        выбранный канал недоступен.
      </Text>
      <PushSection orgId={orgId} channels={channels.data} />
      <PreferencesSection orgId={orgId} />

      {remove.isError && (
        <Alert color="red" title="Канал не удалён" role="alert">
          {removeChannelError(remove.error) ?? errorMessage(remove.error)}
        </Alert>
      )}
      {channels.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка каналов" />
        </Center>
      )}
      {channels.isError && <ErrorAlert error={channels.error} title="Не удалось загрузить каналы" />}
      {channels.data?.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">Каналов нет.</Text>
        </Paper>
      )}
      {channels.data && channels.data.length > 0 && (
        <Table.ScrollContainer minWidth={640}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Канал</Table.Th>
                <Table.Th>Адрес</Table.Th>
                <Table.Th>Состояние</Table.Th>
                <Table.Th aria-label="Действия" />
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {channels.data.map((channel) => {
                const status = VERIFICATION_STATUSES[channel.verificationStatus];
                const title = channelTitle(channel);
                return (
                  <Table.Tr key={channel.id}>
                    <Table.Td>
                      <Text fw={500}>{title}</Text>
                      {channel.consentVersion != null && (
                        <Text size="xs" c="dimmed">
                          согласие {channel.consentVersion}
                          {channel.consentAt != null ? ` от ${formatDateTime(channel.consentAt)}` : ''}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>{channel.maskedAddress}</Table.Td>
                    <Table.Td>
                      <Badge color={status.color} variant="light">
                        {status.label}
                      </Badge>
                      {channel.verifiedAt != null && (
                        <Text size="xs" c="dimmed">
                          {formatDateTime(channel.verifiedAt)}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>
                      <Group justify="flex-end">
                        {canRemoveChannel(channel) ? (
                          <Button
                            size="xs"
                            variant="subtle"
                            color="red"
                            aria-label={`Удалить ${title} ${channel.maskedAddress}`}
                            loading={remove.isPending && remove.variables === channel.id}
                            onClick={() => {
                              remove.mutate(channel.id);
                            }}
                          >
                            Удалить
                          </Button>
                        ) : (
                          <Text size="xs" c="dimmed">
                            основной канал
                          </Text>
                        )}
                      </Group>
                    </Table.Td>
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Stack>
  );
}
