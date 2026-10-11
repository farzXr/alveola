// Правила тревог: перечень, создание, изменение и удаление (US-501,
// FR-52). Один компонент для страницы устройства (правила одного
// устройства, устройство нового правила задано) и страницы правил (все
// правила организации или выбранного устройства, устройство нового правила
// выбирается в форме).
//
// Кнопки изменения видны только ролям с правом device.manage на
// устройство правила (permissions.ts): владельцу и администраторам
// организации — у всех правил, администратору площадки — у правил
// устройств его площадки (площадка правила — effectiveSiteId; US-208:
// администратор на корпусе А и наблюдатель на корпусе Б меняет правила
// только корпуса А). Наблюдатель и оператор видят перечень без них.
import { Alert, Badge, Button, Center, Group, Loader, Modal, Paper, Stack, Table, Text, Title } from '@mantine/core';
import { useState } from 'react';
import type { DeviceRow } from '../devices.ts';
import { errorMessage } from '../errors.ts';
import { can, canSomewhere, useAccess } from '../permissions.ts';
import {
  DEFAULT_FOR_DURATION_SEC,
  DEFAULT_REPEAT_INTERVAL_SEC,
  DEFAULT_SEVERITY,
  defaultHysteresis,
  formatMetricValue,
  formatRepeat,
  ruleCondition,
  useDeleteRule,
  useRules,
  type ThresholdRule,
} from '../rules.ts';
import { SeverityBadge } from './AlertBadges.tsx';
import { ErrorAlert } from './ErrorAlert.tsx';
import { RuleEditor, type RuleEditorTarget } from './RuleEditor.tsx';

interface RulesSectionProps {
  orgId: string;
  /** Правила одного устройства; undefined — все правила организации. */
  deviceId?: string;
  /**
   * Площадка устройства deviceId (страница устройства): право на новое
   * правило. undefined — площадка берётся из devices.
   */
  siteId?: string | null;
  /**
   * Устройства организации: столбец «Устройство» и выбор устройства в
   * форме нового правила (страница правил). undefined — страница
   * устройства: столбца нет, новое правило — для deviceId.
   */
  devices?: DeviceRow[];
}

/** Возврат, выдержка и напоминания одной строкой: «возврат 950 ppm · выдержка 60 с · каждые 15 мин». */
function ruleTiming(rule: ThresholdRule): string {
  const hysteresis = rule.hysteresisValue ?? defaultHysteresis(rule.operator, rule.value);
  const parts = [
    `возврат ${formatMetricValue(rule.metric, hysteresis)}${rule.hysteresisValue == null ? ' (по умолчанию)' : ''}`,
    `выдержка ${rule.forDurationSec ?? DEFAULT_FOR_DURATION_SEC} с`,
    formatRepeat(rule.repeatIntervalSec ?? DEFAULT_REPEAT_INTERVAL_SEC),
  ];
  return parts.join(' · ');
}

interface DeleteRuleProps {
  orgId: string;
  rule: ThresholdRule;
  onClose: () => void;
}

// Состояние удаления живёт в содержимом окна: Mantine убирает его после
// закрытия, и ошибка прошлой попытки не всплывает при следующем открытии.
function DeleteRuleConfirm({ orgId, rule, onClose }: DeleteRuleProps) {
  const remove = useDeleteRule(orgId);
  return (
    <Stack>
      <Text>
        Удалить правило «{ruleCondition(rule)}»? Тревоги по нему больше не создаются, открытые тревоги правила
        закроются.
      </Text>
      {remove.isError && (
        <Alert color="red" role="alert">
          {errorMessage(remove.error)}
        </Alert>
      )}
      <Group justify="flex-end">
        <Button variant="default" onClick={onClose}>
          Отмена
        </Button>
        <Button
          color="red"
          loading={remove.isPending}
          onClick={() => {
            remove.mutate(rule.id, { onSuccess: onClose });
          }}
        >
          Удалить
        </Button>
      </Group>
    </Stack>
  );
}

export function RulesSection({ orgId, deviceId, siteId, devices }: RulesSectionProps) {
  const access = useAccess();
  // Столбец действий — если хоть одно правило может оказаться изменяемым.
  const canManage = canSomewhere(access, 'manageRules');
  const rules = useRules(orgId, deviceId);
  // Окна: что показывать и открыто ли. Содержимое остаётся прежним,
  // пока окно гаснет после закрытия, — иначе оно опустело бы на время
  // анимации.
  const [editor, setEditor] = useState<RuleEditorTarget | null>(null);
  const [editorOpened, setEditorOpened] = useState(false);
  const [deleting, setDeleting] = useState<ThresholdRule | null>(null);
  const [deleteOpened, setDeleteOpened] = useState(false);
  const openEditor = (target: RuleEditorTarget) => {
    setEditor(target);
    setEditorOpened(true);
  };
  const closeEditor = () => {
    setEditorOpened(false);
  };
  const closeDelete = () => {
    setDeleteOpened(false);
  };

  const names = new Map(devices?.map((d) => [d.device.deviceId, d.name]));
  // Новое правило — только для устройств, на которые есть device.manage.
  const manageable = devices?.filter((d) => can(access, 'manageRules', d.device.siteId));
  const deviceOptions = manageable?.map((d) => ({ value: d.device.deviceId, label: d.name }));
  // Устройство нового правила: заданное (страница устройства, фильтр
  // страницы правил) либо выбираемое в форме — тогда первое по порядку.
  const newRuleDevice = deviceId ?? manageable?.[0]?.device.deviceId ?? '';
  const noDevices = devices !== undefined && devices.length === 0;
  const deviceSite =
    siteId !== undefined ? siteId : (devices?.find((d) => d.device.deviceId === deviceId)?.device.siteId ?? null);
  // Роли организации видят кнопку и без устройств (она недоступна, пока
  // устройств нет); роли площадки — если есть устройство их площадки.
  const canCreate =
    deviceId === undefined
      ? can(access, 'manageRules') || (manageable?.length ?? 0) > 0
      : can(access, 'manageRules', deviceSite);

  return (
    <Stack gap="sm">
      <Group justify="space-between">
        <Title order={3}>Правила тревог</Title>
        {canCreate && (
          <Button
            onClick={() => {
              openEditor({ kind: 'create', deviceId: newRuleDevice });
            }}
            disabled={noDevices || newRuleDevice === ''}
          >
            Добавить правило
          </Button>
        )}
      </Group>

      {rules.isPending && (
        <Center p="md">
          <Loader aria-label="Загрузка правил" />
        </Center>
      )}
      {rules.isError && <ErrorAlert error={rules.error} title="Не удалось загрузить правила" />}
      {rules.data?.length === 0 && (
        <Paper withBorder p="md">
          <Text c="dimmed">
            {noDevices
              ? 'Правила задаются для устройства — сначала привяжите устройство.'
              : 'Правил нет: тревоги по показаниям не создаются. Тревога о потере связи работает без правил.'}
          </Text>
        </Paper>
      )}
      {rules.data && rules.data.length > 0 && (
        <Table.ScrollContainer minWidth={720}>
          <Table verticalSpacing="sm" striped>
            <Table.Thead>
              <Table.Tr>
                {devices && <Table.Th>Устройство</Table.Th>}
                <Table.Th>Условие</Table.Th>
                <Table.Th>Критичность</Table.Th>
                <Table.Th>Закрытие и напоминания</Table.Th>
                {canManage && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {rules.data.map((rule) => (
                <Table.Tr key={rule.id}>
                  {devices && (
                    <Table.Td>
                      {rule.scope === 'device' ? (names.get(rule.deviceId) ?? 'Отвязанное устройство') : 'Площадка'}
                    </Table.Td>
                  )}
                  <Table.Td>
                    <Group gap={6} wrap="nowrap">
                      <Text fw={500}>{ruleCondition(rule)}</Text>
                      {!rule.enabled && (
                        <Badge color="gray" variant="outline" size="sm">
                          выключено
                        </Badge>
                      )}
                    </Group>
                  </Table.Td>
                  <Table.Td>
                    <SeverityBadge severity={rule.severity ?? DEFAULT_SEVERITY} />
                  </Table.Td>
                  <Table.Td>
                    <Text size="sm" c="dimmed">
                      {ruleTiming(rule)}
                    </Text>
                  </Table.Td>
                  {canManage && (
                    <Table.Td>
                      {can(access, 'manageRules', rule.effectiveSiteId) && (
                        <Group gap="xs" justify="flex-end" wrap="nowrap">
                          <Button
                            size="xs"
                            variant="default"
                            aria-label={`Изменить правило ${ruleCondition(rule)}`}
                            onClick={() => {
                              openEditor({ kind: 'edit', ruleId: rule.id });
                            }}
                          >
                            Изменить
                          </Button>
                          <Button
                            size="xs"
                            variant="subtle"
                            color="red"
                            aria-label={`Удалить правило ${ruleCondition(rule)}`}
                            onClick={() => {
                              setDeleting(rule);
                              setDeleteOpened(true);
                            }}
                          >
                            Удалить
                          </Button>
                        </Group>
                      )}
                    </Table.Td>
                  )}
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}

      <RuleEditor
        orgId={orgId}
        opened={editorOpened}
        target={editor}
        devices={deviceId === undefined ? deviceOptions : undefined}
        onClose={closeEditor}
      />
      <Modal opened={deleteOpened} onClose={closeDelete} title="Удаление правила">
        {deleting && <DeleteRuleConfirm orgId={orgId} rule={deleting} onClose={closeDelete} />}
      </Modal>
    </Stack>
  );
}
