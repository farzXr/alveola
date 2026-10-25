// Вход через корпоративный SSO — настройки федерации организации (FR-3,
// UC_SSO_CONFIG; R1.8.3). Только владелец (organization.manage_billing).
//
// Тариф без федерации и выключенный признак corporate-sso — ответ 403
// plan-feature-unavailable: раздел показывает пояснение сервера вместо
// формы. Форма отправляет настройки целиком с If-Match; на 412 —
// перечитывает их. Секрет клиента OIDC в ответах не возвращается: пустое
// поле при изменении — прежний секрет. Ссылку входа (loginUrl)
// администратор раздаёт пользователям: по ней страница входа показывает
// «Войти через SSO».
import { ApiError, fieldErrors } from '@alveola/api-client';
import {
  Alert,
  Badge,
  Button,
  Code,
  Group,
  Loader,
  NativeSelect,
  Paper,
  PasswordInput,
  Stack,
  Switch,
  Text,
  TextInput,
  Title,
} from '@mantine/core';
import { useState } from 'react';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import {
  SSO_STATUSES,
  isFeatureUnavailable,
  parseDomains,
  useSaveSso,
  useSsoConfig,
  type SsoConfig,
  type SsoConfigRequest,
} from '../sso.ts';
import { ErrorAlert } from './ErrorAlert.tsx';

type Protocol = SsoConfigRequest['protocol'];

interface FormProps {
  orgId: string;
  initial: SsoConfig;
  etag: string;
  onSaved: () => void;
  onStale: () => void;
}

// Форма — по версии (key у вызывающего): сохранённые настройки приходят с
// новой версией, и форма пересоздаётся из них.
function SsoForm({ orgId, initial, etag, onSaved, onStale }: FormProps) {
  const save = useSaveSso(orgId);
  const [enabled, setEnabled] = useState(initial.status === 'notConfigured' ? true : initial.enabled);
  const [protocol, setProtocol] = useState<Protocol>(initial.protocol ?? 'oidc');
  const [metadataUrl, setMetadataUrl] = useState(initial.metadataUrl ?? '');
  const [clientId, setClientId] = useState(initial.clientId ?? '');
  const [clientSecret, setClientSecret] = useState('');
  const [domains, setDomains] = useState(initial.allowedEmailDomains.join(', '));
  const errors = fieldErrors(save.error);
  const configured = initial.status !== 'notConfigured';

  const submit = () => {
    const body: SsoConfigRequest = {
      enabled,
      protocol,
      metadataUrl: metadataUrl.trim(),
      allowedEmailDomains: parseDomains(domains),
    };
    if (protocol === 'oidc') {
      body.clientId = clientId.trim();
      if (clientSecret !== '') body.clientSecret = clientSecret;
    }
    save.mutate(
      { etag, body },
      {
        onSuccess: onSaved,
        onError: (error) => {
          if (error instanceof ApiError && error.status === 412) onStale();
        },
      },
    );
  };

  return (
    <Stack>
      <Switch
        label="Вход через корпоративный SSO включён"
        description="Выключенный провайдер сохраняется, но войти через него нельзя."
        checked={enabled}
        onChange={(e) => {
          setEnabled(e.currentTarget.checked);
        }}
      />
      <NativeSelect
        label="Протокол"
        data={[
          { value: 'oidc', label: 'OpenID Connect' },
          { value: 'saml', label: 'SAML 2.0' },
        ]}
        value={protocol}
        error={errors.protocol}
        onChange={(e) => {
          const v = e.currentTarget.value;
          if (v === 'oidc' || v === 'saml') setProtocol(v);
        }}
      />
      <TextInput
        label={protocol === 'oidc' ? 'Адрес документа обнаружения OIDC' : 'Адрес метаданных SAML'}
        description={
          protocol === 'oidc'
            ? 'https://…/.well-known/openid-configuration провайдера организации'
            : 'https://… — метаданные провайдера; атрибуты: mail, givenName, sn (OID X.500)'
        }
        value={metadataUrl}
        error={errors.metadataUrl}
        onChange={(e) => {
          setMetadataUrl(e.currentTarget.value);
        }}
      />
      {protocol === 'oidc' && (
        <Group grow align="flex-start">
          <TextInput
            label="Идентификатор клиента"
            value={clientId}
            error={errors.clientId}
            onChange={(e) => {
              setClientId(e.currentTarget.value);
            }}
          />
          <PasswordInput
            label="Секрет клиента"
            placeholder={configured && initial.protocol === 'oidc' ? 'не менять' : ''}
            value={clientSecret}
            error={errors.clientSecret}
            onChange={(e) => {
              setClientSecret(e.currentTarget.value);
            }}
          />
        </Group>
      )}
      <TextInput
        label="Домены адресов"
        description="Через запятую. Вход допускается только с адресами этих доменов, без поддоменов."
        placeholder="school42.ru"
        value={domains}
        error={errors.allowedEmailDomains}
        onChange={(e) => {
          setDomains(e.currentTarget.value);
        }}
      />
      {save.isError && !(save.error instanceof ApiError && save.error.status === 412) && (
        <Alert color="red" title="Настройки не сохранены" role="alert">
          {errorMessage(save.error)}
        </Alert>
      )}
      <Group justify="flex-end">
        <Button loading={save.isPending} onClick={submit}>
          Сохранить
        </Button>
      </Group>
    </Stack>
  );
}

function SsoSummary({ config }: { config: SsoConfig }) {
  const status = SSO_STATUSES[config.status];
  return (
    <Stack gap="xs">
      <Group gap="sm">
        <Text fw={500}>Состояние</Text>
        <Badge color={status.color} variant="light">
          {status.label}
        </Badge>
        {config.verifiedAt !== undefined && (
          <Text size="sm" c="dimmed">
            первый вход — {formatDateTime(config.verifiedAt)}
          </Text>
        )}
      </Group>
      {config.status === 'error' && config.lastError !== undefined && (
        <Alert color="red" title="Провайдер не зарегистрирован" role="alert">
          {config.lastError}
        </Alert>
      )}
      {config.status !== 'notConfigured' && (
        <div>
          <Text size="sm">Ссылка для входа сотрудников:</Text>
          <Code block>{config.loginUrl}</Code>
          <Text size="xs" c="dimmed">
            Новые сотрудники получают доступ по приглашению: войдите им через SSO по этой ссылке и примите приглашение.
          </Text>
        </div>
      )}
    </Stack>
  );
}

export function SsoSection({ orgId }: { orgId: string }) {
  const sso = useSsoConfig(orgId);
  const [stale, setStale] = useState(false);
  const [saved, setSaved] = useState(false);

  return (
    <Paper withBorder p="md">
      <Stack>
        <Title order={3}>Вход через корпоративный SSO</Title>
        {sso.isPending && <Loader size="sm" aria-label="Загрузка настроек SSO" />}
        {sso.isError &&
          (isFeatureUnavailable(sso.error) ? (
            <Text c="dimmed">{errorMessage(sso.error)}</Text>
          ) : (
            <ErrorAlert error={sso.error} title="Не удалось загрузить настройки SSO" />
          ))}
        {stale && (
          <Alert color="yellow" title="Настройки изменены в другом окне" role="alert">
            Ниже — текущие настройки. Повторите изменение.
          </Alert>
        )}
        {sso.data && (
          <>
            <SsoSummary config={sso.data.config} />
            <SsoForm
              key={sso.data.etag}
              orgId={orgId}
              initial={sso.data.config}
              etag={sso.data.etag}
              onSaved={() => {
                setStale(false);
                setSaved(true);
              }}
              onStale={() => {
                setSaved(false);
                setStale(true);
                void sso.refetch();
              }}
            />
          </>
        )}
        {saved && (
          <Text size="sm" c="green">
            Настройки сохранены.
          </Text>
        )}
      </Stack>
    </Paper>
  );
}
