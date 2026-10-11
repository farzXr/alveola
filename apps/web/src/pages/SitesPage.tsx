// Площадки организации (US-206, FR-53, FR-59, FR-11a): перечень,
// создание, переименование и удаление.
//
// Перечень видят все: роли организации — все площадки, роль площадки —
// только свои (сервер сужает перечень сам, FR-10a). Создание и удаление —
// владельцу и администраторам организации (manageSites), переименование —
// ещё и администратору этой площадки (administerSite). Удаление площадки,
// на которую ссылаются устройства или правила, сервер отклоняет (409
// site-not-empty) с перечнем — окно удаления называет каждое устройство
// со ссылкой на его страницу, где его можно открепить.
import { blockingReferencesOf, fieldErrors } from '@alveola/api-client';
import {
  Alert,
  Anchor,
  Badge,
  Button,
  Center,
  Group,
  List,
  Loader,
  Modal,
  Paper,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
} from '@mantine/core';
import { useState, type SubmitEvent } from 'react';
import { Link } from 'react-router';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { useDeviceRows } from '../devices.ts';
import { errorMessage } from '../errors.ts';
import { devicePath, sitePath } from '../paths.ts';
import { can, useAccess } from '../permissions.ts';
import { SITE_ROLE_LABELS } from '../roles.ts';
import { ruleCondition, useRules } from '../rules.ts';
import { useOrganizationId } from '../session.ts';
import {
  SITE_DESCRIPTION_MAX,
  SITE_NAME_MAX,
  isStaleSite,
  splitBlocking,
  useCreateSite,
  useDeleteSite,
  useRenameSite,
  useSite,
  useSites,
  type Site,
  type SiteInput,
} from '../sites.ts';
import { usageRows, useUsage, warningText } from '../usage.ts';

/** Нарушения полей формы площадки: свои (до запроса) и сервера (422). */
interface SiteFormErrors {
  name?: string;
  description?: string;
}

/** Проверка формы до запроса: те же пределы, что у сервера. */
function validateSite(name: string, description: string): SiteFormErrors {
  const errors: SiteFormErrors = {};
  if (name === '') errors.name = 'Укажите название площадки';
  else if (name.length > SITE_NAME_MAX) errors.name = `Не длиннее ${SITE_NAME_MAX} символов`;
  if (description.length > SITE_DESCRIPTION_MAX) errors.description = `Не длиннее ${SITE_DESCRIPTION_MAX} символов`;
  return errors;
}

/** Площадки тарифа: создано, предел и предупреждение сервера. */
function SiteSeats({ orgId }: { orgId: string }) {
  const usage = useUsage(orgId);
  const sites = usage.data ? usageRows(usage.data).find((row) => row.resource === 'sites') : undefined;
  if (!sites) return null;
  return (
    <Stack gap={4}>
      <Text size="sm">
        Создано площадок: {sites.current} из {sites.limit}.
      </Text>
      {sites.warning && (
        <Alert color={sites.warning.exhausted ? 'red' : 'yellow'} role="alert">
          {warningText(sites.warning)}
        </Alert>
      )}
    </Stack>
  );
}

function CreateSiteForm({ orgId }: { orgId: string }) {
  const create = useCreateSite(orgId);
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [errors, setErrors] = useState<SiteFormErrors>({});
  const [created, setCreated] = useState<string | null>(null);

  const server = fieldErrors(create.error);
  // 409 (имя занято — причина в detail) и 429 quota-exceeded (предел
  // площадок тарифа — по полю quota) показывает errorMessage.
  const formError = create.isError && server.name === undefined && server.description === undefined;

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const siteName = name.trim();
    const text = description.trim();
    const next = validateSite(siteName, text);
    setErrors(next);
    setCreated(null);
    if (Object.keys(next).length > 0) return;
    const input: SiteInput = text === '' ? { name: siteName } : { name: siteName, description: text };
    create.mutate(input, {
      onSuccess: (site) => {
        setCreated(site.name);
        setName('');
        setDescription('');
      },
    });
  };

  return (
    <Paper withBorder p="md">
      <Stack gap="sm">
        <Title order={4}>Новая площадка</Title>
        <SiteSeats orgId={orgId} />
        <form onSubmit={submit} noValidate>
          <Group align="flex-start" gap="sm" wrap="wrap">
            <TextInput
              label="Название"
              description="Например, «Корпус А»; уникально в организации"
              value={name}
              onChange={(event) => {
                setName(event.currentTarget.value);
              }}
              error={errors.name ?? server.name}
              miw={240}
            />
            <TextInput
              label="Описание"
              description="Необязательно: адрес или назначение"
              value={description}
              onChange={(event) => {
                setDescription(event.currentTarget.value);
              }}
              error={errors.description ?? server.description}
              miw={280}
            />
            <Button type="submit" mt={45} loading={create.isPending}>
              Создать
            </Button>
          </Group>
        </form>
        {created && (
          <Alert color="green" role="status">
            Площадка «{created}» создана. Закрепите за ней устройства на их страницах или в перечне устройств.
          </Alert>
        )}
        {formError && <ErrorAlert error={create.error} title="Площадка не создана" />}
      </Stack>
    </Paper>
  );
}

/** Что изменилось в площадке между двумя версиями — для пояснения после 412. */
function siteChanges(before: Site, after: Site): string[] {
  const out: string[] = [];
  if (before.name !== after.name) out.push(`название: «${before.name}» → «${after.name}»`);
  if ((before.description ?? '') !== (after.description ?? '')) out.push('описание изменено');
  return out;
}

/**
 * Переименование с версией, полученной при открытии окна (ETag карточки →
 * If-Match). Если площадку за это время изменили, сервер отвечает 412:
 * форма перечитывает площадку, показывает, что изменилось, и заполняется
 * текущей версией — чужое изменение не перезаписывается молча.
 */
function RenameSite({ orgId, siteId, onClose }: { orgId: string; siteId: string; onClose: () => void }) {
  const current = useSite(orgId, siteId);
  const rename = useRenameSite(orgId);
  const [changes, setChanges] = useState<string[] | null>(null);

  if (current.isPending) {
    return (
      <Center p="md">
        <Loader aria-label="Загрузка площадки" />
      </Center>
    );
  }
  if (current.isError) return <ErrorAlert error={current.error} title="Площадка недоступна" />;

  const { site, etag } = current.data;
  const submit = (name: string, description: string) => {
    // В теле — имя (обязательно по схеме SiteRequest) и описание, только
    // если оно изменилось: отсутствие поля сервер понимает как «не менять».
    const nameChanged = name !== site.name;
    const descriptionChanged = description !== (site.description ?? '');
    if (!nameChanged && !descriptionChanged) {
      onClose();
      return;
    }
    const body: SiteInput = descriptionChanged ? { name, description } : { name };
    rename.mutate(
      { siteId, etag, body },
      {
        onSuccess: onClose,
        onError: (error) => {
          if (!isStaleSite(error)) return;
          void current.refetch().then((fresh) => {
            if (fresh.data) setChanges(siteChanges(site, fresh.data.site));
          });
        },
      },
    );
  };

  const stale = isStaleSite(rename.error);
  return (
    <Stack>
      {changes && (
        <Alert color="yellow" title="Площадку изменили, пока вы её редактировали" role="alert">
          <Text size="sm">Форма показывает текущую версию. Проверьте значения и сохраните ещё раз.</Text>
          {changes.length > 0 && (
            <List size="sm" mt={4}>
              {changes.map((c) => (
                <List.Item key={c}>{c}</List.Item>
              ))}
            </List>
          )}
        </Alert>
      )}
      <SiteForm
        key={etag}
        site={site}
        error={stale ? null : rename.error}
        pending={rename.isPending || current.isFetching}
        onSubmit={submit}
        onCancel={onClose}
      />
    </Stack>
  );
}

interface SiteFormProps {
  site: Site;
  error: unknown;
  pending: boolean;
  onSubmit: (name: string, description: string) => void;
  onCancel: () => void;
}

function SiteForm({ site, error, pending, onSubmit, onCancel }: SiteFormProps) {
  const [name, setName] = useState(site.name);
  const [description, setDescription] = useState(site.description ?? '');
  const [errors, setErrors] = useState<SiteFormErrors>({});
  const server = fieldErrors(error);
  const formError = error != null && server.name === undefined && server.description === undefined;

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const siteName = name.trim();
    const text = description.trim();
    const next = validateSite(siteName, text);
    setErrors(next);
    if (Object.keys(next).length > 0) return;
    onSubmit(siteName, text);
  };

  return (
    <form onSubmit={submit} noValidate>
      <Stack gap="sm">
        <TextInput
          label="Название"
          value={name}
          onChange={(event) => {
            setName(event.currentTarget.value);
          }}
          error={errors.name ?? server.name}
          data-autofocus
        />
        <TextInput
          label="Описание"
          value={description}
          onChange={(event) => {
            setDescription(event.currentTarget.value);
          }}
          error={errors.description ?? server.description}
        />
        {formError && <ErrorAlert error={error} title="Площадка не переименована" />}
        <Group justify="flex-end">
          <Button variant="default" onClick={onCancel}>
            Отмена
          </Button>
          <Button type="submit" loading={pending}>
            Сохранить
          </Button>
        </Group>
      </Stack>
    </form>
  );
}

/**
 * Удерживающие площадку ресурсы: устройства — по подписи со ссылкой на
 * страницу (там площадку можно сменить или снять), правила — по условию.
 * Перечни устройств и правил запрашиваются только здесь: окно удаления
 * без отказа их не требует.
 */
function BlockingList({ orgId, deviceIds, ruleIds }: { orgId: string; deviceIds: string[]; ruleIds: string[] }) {
  const devices = useDeviceRows(orgId);
  const rules = useRules(orgId);
  const deviceName = new Map(devices.data?.map((row) => [row.device.deviceId, row.name]));
  const ruleOf = new Map(rules.data?.map((rule) => [rule.id, rule]));
  return (
    <Stack gap={4}>
      {deviceIds.length > 0 && <Text size="sm">Закреплённые устройства ({deviceIds.length}):</Text>}
      {deviceIds.length > 0 && (
        <List size="sm">
          {deviceIds.map((id) => (
            <List.Item key={id}>
              <Anchor component={Link} to={devicePath(id)}>
                {deviceName.get(id) ?? id}
              </Anchor>
            </List.Item>
          ))}
        </List>
      )}
      {ruleIds.length > 0 && <Text size="sm">Правила площадки ({ruleIds.length}):</Text>}
      {ruleIds.length > 0 && (
        <List size="sm">
          {ruleIds.map((id) => {
            const rule = ruleOf.get(id);
            return <List.Item key={id}>{rule ? ruleCondition(rule) : id}</List.Item>;
          })}
        </List>
      )}
    </Stack>
  );
}

// Состояние удаления живёт в содержимом окна: каждое открытие — новый
// экземпляр (key у вызывающего), и отказ прошлой попытки не всплывает.
function DeleteSiteConfirm({ orgId, site, onClose }: { orgId: string; site: Site; onClose: () => void }) {
  const remove = useDeleteSite(orgId);
  const refs = blockingReferencesOf(remove.error);
  const blocking = refs ? splitBlocking(refs) : undefined;
  return (
    <Stack>
      <Text>Удалить площадку «{site.name}»?</Text>
      <Text size="sm">
        Роли, выданные на площадку, будут отозваны. Каскадного удаления нет: закреплённые устройства нужно сначала
        открепить или перенести на другую площадку.
      </Text>
      {blocking && (
        <Alert color="red" title="Площадка не удалена: на неё ссылаются" role="alert">
          <Stack gap={4}>
            <Text size="sm">{errorMessage(remove.error)}</Text>
            <BlockingList orgId={orgId} deviceIds={blocking.deviceIds} ruleIds={blocking.ruleIds} />
          </Stack>
        </Alert>
      )}
      {remove.isError && !blocking && <ErrorAlert error={remove.error} title="Площадка не удалена" />}
      <Group justify="flex-end">
        <Button variant="default" onClick={onClose}>
          {blocking ? 'Закрыть' : 'Отмена'}
        </Button>
        <Button
          color="red"
          loading={remove.isPending}
          onClick={() => {
            remove.mutate(site.siteId, { onSuccess: onClose });
          }}
        >
          Удалить
        </Button>
      </Group>
    </Stack>
  );
}

type Dialog = { kind: 'rename'; site: Site } | { kind: 'delete'; site: Site };

export function SitesPage() {
  const orgId = useOrganizationId();
  const access = useAccess();
  const canManage = can(access, 'manageSites');
  const sites = useSites(orgId);
  // Как у отвязки (R0.9.5): площадка окна хранится отдельно от opened,
  // чтобы содержимое не исчезало, пока окно гаснет; session — ключ окна.
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [opened, setOpened] = useState(false);
  const [session, setSession] = useState(0);
  const open = (next: Dialog) => {
    setDialog(next);
    setSession((n) => n + 1);
    setOpened(true);
  };
  const close = () => {
    setOpened(false);
  };
  const roleColumn = access.siteRoles.size > 0 && access.orgRole === undefined;
  const actions = canManage || (sites.data?.some((site) => can(access, 'administerSite', site.siteId)) ?? false);

  return (
    <Stack>
      <Title order={2}>Площадки</Title>
      <Text size="sm" c="dimmed">
        Площадка — здание или объект: устройства закрепляются за площадками, а роли на площадке дают доступ только к её
        устройствам, правилам и тревогам.
      </Text>
      {canManage && <CreateSiteForm orgId={orgId} />}

      {sites.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка площадок" />
        </Center>
      )}
      {sites.isError && <ErrorAlert error={sites.error} title="Не удалось загрузить площадки" />}
      {sites.data?.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">
            Площадок пока нет.
            {canManage
              ? ' Создайте площадку для каждого здания и закрепите за ней устройства.'
              : ' Площадки создают владелец и администраторы организации.'}
          </Text>
        </Paper>
      )}
      {sites.data && sites.data.length > 0 && (
        <Table.ScrollContainer minWidth={640}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Площадка</Table.Th>
                <Table.Th>Устройств</Table.Th>
                {roleColumn && <Table.Th>Ваша роль</Table.Th>}
                {actions && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {sites.data.map((site) => {
                const role = access.siteRoles.get(site.siteId);
                return (
                  <Table.Tr key={site.siteId}>
                    <Table.Td>
                      <Anchor component={Link} to={sitePath(site.siteId)} fw={500}>
                        {site.name}
                      </Anchor>
                      {site.description && (
                        <Text size="xs" c="dimmed">
                          {site.description}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>{site.deviceCount}</Table.Td>
                    {roleColumn && (
                      <Table.Td>
                        {role && (
                          <Badge variant="light" size="sm">
                            {SITE_ROLE_LABELS[role].label}
                          </Badge>
                        )}
                      </Table.Td>
                    )}
                    {actions && (
                      <Table.Td>
                        <Group gap="xs" justify="flex-end" wrap="nowrap">
                          {can(access, 'administerSite', site.siteId) && (
                            <Button
                              size="xs"
                              variant="default"
                              aria-label={`Переименовать ${site.name}`}
                              onClick={() => {
                                open({ kind: 'rename', site });
                              }}
                            >
                              Переименовать
                            </Button>
                          )}
                          {canManage && (
                            <Button
                              size="xs"
                              variant="subtle"
                              color="red"
                              aria-label={`Удалить ${site.name}`}
                              onClick={() => {
                                open({ kind: 'delete', site });
                              }}
                            >
                              Удалить
                            </Button>
                          )}
                        </Group>
                      </Table.Td>
                    )}
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}

      <Modal
        key={session}
        opened={opened}
        onClose={close}
        title={dialog?.kind === 'rename' ? 'Переименование площадки' : 'Удаление площадки'}
      >
        {dialog?.kind === 'rename' && <RenameSite orgId={orgId} siteId={dialog.site.siteId} onClose={close} />}
        {dialog?.kind === 'delete' && <DeleteSiteConfirm orgId={orgId} site={dialog.site} onClose={close} />}
      </Modal>
    </Stack>
  );
}
