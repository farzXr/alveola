// Сообщение об ошибке запроса: общий вид для всех экранов.
import { Alert } from '@mantine/core';
import { errorMessage } from '../errors.ts';

interface ErrorAlertProps {
  error: unknown;
  title?: string;
}

export function ErrorAlert({ error, title = 'Ошибка' }: ErrorAlertProps) {
  return (
    <Alert color="red" title={title} role="alert">
      {errorMessage(error)}
    </Alert>
  );
}
