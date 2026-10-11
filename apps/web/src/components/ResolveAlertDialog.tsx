// Ручное закрытие тревоги с комментарием (US-506, FR-22d).
//
// Закрытие — для случаев, когда причина устранена способом, не видимым по
// показаниям (устройство снято, помещение выведено из эксплуатации).
// Комментарий обязателен: он остаётся в карточке тревоги и объясняет,
// почему тревога снята. Окно предупреждает, что продолжающееся нарушение
// создаст новую тревогу: сервер сбрасывает состояние оценки правила.
import { fieldErrors } from '@alveola/api-client';
import { Alert, Button, Group, Modal, Stack, Text, Textarea } from '@mantine/core';
import { useState } from 'react';
import { RESOLUTION_COMMENT_MAX, RESOLUTION_COMMENT_MIN, resolveError, useResolveAlert, type Alert as AlertT } from '../alerts.ts';
import { errorMessage } from '../errors.ts';

interface ResolveAlertDialogProps {
  orgId: string;
  opened: boolean;
  alert: AlertT;
  onClose: () => void;
}

export function ResolveAlertDialog({ orgId, opened, alert, onClose }: ResolveAlertDialogProps) {
  const resolve = useResolveAlert(orgId);
  const [comment, setComment] = useState('');
  // Длина — в символах, как в контракте (minLength/maxLength), без обрезки
  // пробелов.
  const length = Array.from(comment).length;
  const tooShort = length < RESOLUTION_COMMENT_MIN;
  const serverError = fieldErrors(resolve.error).comment;

  return (
    <Modal
      opened={opened}
      onClose={onClose}
      onExitTransitionEnd={() => {
        resolve.reset();
        setComment('');
      }}
      title="Закрытие тревоги"
    >
      <Stack>
        <Text size="sm">
          Закройте тревогу, если причина устранена способом, который не видно по показаниям. Если нарушение
          продолжается, по нему будет создана новая тревога.
        </Text>
        <Textarea
          label="Комментарий"
          description={`Почему тревога закрывается: от ${String(RESOLUTION_COMMENT_MIN)} до ${String(RESOLUTION_COMMENT_MAX)} символов`}
          required
          rows={4}
          maxLength={RESOLUTION_COMMENT_MAX}
          value={comment}
          error={serverError}
          onChange={(e) => {
            setComment(e.currentTarget.value);
          }}
        />
        {resolve.isError && !serverError && (
          <Alert color="red" title="Тревога не закрыта" role="alert">
            {resolveError(resolve.error) ?? errorMessage(resolve.error)}
          </Alert>
        )}
        <Group justify="flex-end">
          <Button variant="default" onClick={onClose}>
            Отмена
          </Button>
          <Button
            disabled={tooShort}
            loading={resolve.isPending}
            onClick={() => {
              resolve.mutate({ alertId: alert.id, comment }, { onSuccess: onClose });
            }}
          >
            Закрыть тревогу
          </Button>
        </Group>
      </Stack>
    </Modal>
  );
}
