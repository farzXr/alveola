// Окно создания и изменения правила.
//
// Изменение идёт только с версией, полученной при открытии окна (ETag
// карточки правила → If-Match). Если правило за это время изменил кто-то
// другой, сервер отвечает 412: окно перечитывает правило, показывает,
// что именно изменилось, и заполняет форму текущей версией — чужое
// изменение не перезаписывается молча (05-api-contracts-overview.md,
// правило 5 контракта).
import { ApiError, fieldErrors } from '@alveola/api-client';
import { Alert, Center, List, Loader, Modal, Text } from '@mantine/core';
import { useState } from 'react';
import {
  newRuleForm,
  ruleChanges,
  ruleFields,
  ruleForm,
  updateRequest,
  useCreateRule,
  useRule,
  useUpdateRule,
  type RuleFields,
} from '../rules.ts';
import { ErrorAlert } from './ErrorAlert.tsx';
import { RuleForm, type DeviceOption } from './RuleForm.tsx';

/** Что открыто в окне: новое правило (устройство — заранее или на выбор) или изменение. */
export type RuleEditorTarget = { kind: 'create'; deviceId: string } | { kind: 'edit'; ruleId: string };

interface RuleEditorProps {
  orgId: string;
  opened: boolean;
  /**
   * Что показывать. После закрытия остаётся прежним, пока окно гаснет:
   * иначе на время анимации закрытия окно опустело бы. Форма и её
   * состояние создаются заново при каждом открытии (Mantine убирает
   * содержимое закрытого окна).
   */
  target: RuleEditorTarget | null;
  /** Выбор устройства для нового правила; без него — устройство target.deviceId. */
  devices?: DeviceOption[];
  onClose: () => void;
}

const PRECONDITION_FAILED = 'https://api.alveola.ru/problems/precondition-failed';

/** Ошибка, у которой нет места под полем формы: показывается над кнопками. */
function formLevelError(error: unknown): boolean {
  return Object.keys(fieldErrors(error)).length === 0;
}

interface CreateRuleProps {
  orgId: string;
  deviceId: string;
  devices?: DeviceOption[];
  onClose: () => void;
}

function CreateRule({ orgId, deviceId, devices, onClose }: CreateRuleProps) {
  const create = useCreateRule(orgId);
  const submit = (fields: RuleFields) => {
    create.mutate(fields, { onSuccess: onClose });
  };
  return (
    <>
      {/* 429 quota-exceeded — предел правил на устройство: errorMessage
          называет его по problem.quota. */}
      {create.isError && formLevelError(create.error) && (
        <ErrorAlert error={create.error} title="Правило не создано" />
      )}
      <RuleForm
        initial={newRuleForm(deviceId)}
        mode="create"
        devices={devices}
        serverErrors={fieldErrors(create.error)}
        pending={create.isPending}
        onSubmit={submit}
        onCancel={onClose}
      />
    </>
  );
}

function EditRule({ orgId, ruleId, onClose }: { orgId: string; ruleId: string; onClose: () => void }) {
  const current = useRule(orgId, ruleId);
  const update = useUpdateRule(orgId);
  const [changes, setChanges] = useState<string[] | null>(null);

  if (current.isPending) {
    return (
      <Center p="md">
        <Loader aria-label="Загрузка правила" />
      </Center>
    );
  }
  if (current.isError) return <ErrorAlert error={current.error} title="Правило недоступно" />;

  const { rule, etag } = current.data;
  const submit = (fields: RuleFields) => {
    const patch = updateRequest(ruleFields(rule), fields);
    // Ничего не изменено: запрос не нужен (пустое тело — 422).
    if (Object.keys(patch).length === 0) {
      onClose();
      return;
    }
    update.mutate(
      { ruleId, etag, patch },
      {
        onSuccess: onClose,
        onError: (error) => {
          if (!(error instanceof ApiError) || !error.is(PRECONDITION_FAILED)) return;
          // rule — версия, с которой открыта форма; после перечитывания
          // форма пересоздаётся с новой версией (key={etag}).
          void current.refetch().then((fresh) => {
            if (fresh.data) setChanges(ruleChanges(rule, fresh.data.rule));
          });
        },
      },
    );
  };

  const conflict = update.error instanceof ApiError && update.error.is(PRECONDITION_FAILED);
  return (
    <>
      {changes && (
        <Alert color="yellow" title="Правило изменили, пока вы его редактировали" role="alert">
          <Text size="sm">Форма показывает текущую версию правила. Проверьте значения и сохраните изменения ещё раз.</Text>
          {changes.length > 0 && (
            <List size="sm" mt={4}>
              {changes.map((c) => (
                <List.Item key={c}>{c}</List.Item>
              ))}
            </List>
          )}
        </Alert>
      )}
      {update.isError && !conflict && formLevelError(update.error) && (
        <ErrorAlert error={update.error} title="Правило не изменено" />
      )}
      <RuleForm
        key={etag}
        initial={ruleForm(rule)}
        mode="edit"
        serverErrors={fieldErrors(update.error)}
        pending={update.isPending || current.isFetching}
        onSubmit={submit}
        onCancel={onClose}
      />
    </>
  );
}

export function RuleEditor({ orgId, opened, target, devices, onClose }: RuleEditorProps) {
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title={target?.kind === 'edit' ? 'Изменение правила' : 'Новое правило'}
      size="lg"
    >
      {target?.kind === 'create' && (
        <CreateRule orgId={orgId} deviceId={target.deviceId} devices={devices} onClose={onClose} />
      )}
      {target?.kind === 'edit' && <EditRule orgId={orgId} ruleId={target.ruleId} onClose={onClose} />}
    </Modal>
  );
}
