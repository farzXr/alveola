// Ссылка на политику обработки персональных данных (R1.8.6): открывается
// в новой вкладке, без доступа страницы политики к окну приложения.
import { Anchor } from '@mantine/core';
import { PRIVACY_POLICY_LABEL, PRIVACY_POLICY_URL } from '../privacy.ts';

export function PrivacyPolicyLink() {
  return (
    <Anchor href={PRIVACY_POLICY_URL} target="_blank" rel="noopener noreferrer" size="xs" c="dimmed">
      {PRIVACY_POLICY_LABEL}
    </Anchor>
  );
}
