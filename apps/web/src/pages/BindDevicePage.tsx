// Привязка устройства к организации (US-302, FR-14, FR-14a, FR-15).
//
// Серийный номер сам по себе не секрет, поэтому нужен ещё код привязки с
// наклейки на корпусе. Ответ сервера на «устройства нет», «привязано к
// другой организации», «код неверен» и «попытки временно заблокированы»
// один — 404 (FR-51): экран не может и не должен их различать и называет
// все причины сразу. После привязки — страница устройства: там следующий
// шаг, правило тревоги (US-501).
//
// Если в организации есть площадки, устройство можно сразу закрепить за
// одной из них (DeviceBindRequest.siteId, FR-54, R1.3.12); без выбора
// оно нераспределённое — его видят только роли организации (FR-10a).
import { ApiError, fieldErrors } from '@alveola/api-client';
import { Alert, Anchor, Button, Group, NativeSelect, Paper, Stack, Text, TextInput, Title } from '@mantine/core';
import { useState, type SubmitEvent } from 'react';
import { Link, useNavigate } from 'react-router';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { CLAIM_CODE_LENGTH, parseClaimCode, useBindDevice } from '../devices.ts';
import { PATHS, devicePath } from '../paths.ts';
import { useCan } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';
import { useSites } from '../sites.ts';

/** Наибольшая длина подписи помещения (сервер: 422 /room). */
const ROOM_MAX = 100;

const NOT_FOUND = 'https://api.alveola.ru/problems/not-found';

interface FormErrors {
  serialNumber?: string;
  claimCode?: string;
  room?: string;
  siteId?: string;
}

/**
 * Нарушения по полям из ответа 422: указатели — имена полей тела запроса
 * контракта (/serialNumber, /claimCode, /room, /siteId).
 */
function serverErrors(error: unknown): FormErrors {
  const f = fieldErrors(error);
  return {
    serialNumber: f.serialNumber,
    claimCode: f.claimCode,
    room: f.room,
    siteId: f.siteId,
  };
}

export function BindDevicePage() {
  const orgId = useOrganizationId();
  const canBind = useCan('bindDevice');
  const navigate = useNavigate();
  const bind = useBindDevice(orgId);
  const sites = useSites(orgId);
  const [serial, setSerial] = useState('');
  const [code, setCode] = useState('');
  const [room, setRoom] = useState('');
  // Пустая строка — не закреплять.
  const [siteId, setSiteId] = useState('');
  const [errors, setErrors] = useState<FormErrors>({});

  if (!canBind) {
    return (
      <Stack>
        <Title order={2}>Привязка устройства</Title>
        <Alert color="blue" role="alert">
          Привязывать устройства могут владелец и администраторы организации.
        </Alert>
        <Anchor component={Link} to={PATHS.devices}>
          ← Устройства
        </Anchor>
      </Stack>
    );
  }

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const serialNumber = serial.trim();
    const claimCode = parseClaimCode(code);
    const roomLabel = room.trim();
    const next: FormErrors = {};
    if (serialNumber === '') next.serialNumber = 'Укажите серийный номер с корпуса';
    if (claimCode === undefined) {
      next.claimCode = `Код привязки — ${CLAIM_CODE_LENGTH} символов с наклейки: цифры и латинские буквы`;
    }
    if (roomLabel.length > ROOM_MAX) next.room = `Не длиннее ${ROOM_MAX} символов`;
    setErrors(next);
    if (claimCode === undefined || Object.keys(next).length > 0) return;
    bind.mutate(
      {
        serialNumber,
        claimCode,
        ...(roomLabel === '' ? {} : { room: roomLabel }),
        ...(siteId === '' ? {} : { siteId }),
      },
      {
        onSuccess: (device) => {
          void navigate(devicePath(device.deviceId));
        },
      },
    );
  };

  const fromServer = serverErrors(bind.error);
  const fieldLevel = Object.values(fromServer).some((e) => e !== undefined);
  const notFound = bind.error instanceof ApiError && bind.error.is(NOT_FOUND);

  return (
    <Stack maw={560}>
      <Anchor component={Link} to={PATHS.devices} size="sm">
        ← Устройства
      </Anchor>
      <Title order={2}>Привязка устройства</Title>
      <Text size="sm" c="dimmed">
        Серийный номер и код привязки напечатаны на наклейке на корпусе устройства. Код одноразовый: после привязки он
        гаснет, а при отвязке выдаётся новый.
      </Text>
      <Paper withBorder p="md">
        <form onSubmit={submit} noValidate>
          <Stack gap="sm">
            <TextInput
              label="Серийный номер"
              value={serial}
              onChange={(event) => {
                setSerial(event.currentTarget.value);
              }}
              error={errors.serialNumber ?? fromServer.serialNumber}
              autoComplete="off"
            />
            <TextInput
              label="Код привязки"
              description="10 символов, например ABCDE-FGHJK; регистр, пробелы и дефис не важны"
              value={code}
              onChange={(event) => {
                setCode(event.currentTarget.value);
              }}
              error={errors.claimCode ?? fromServer.claimCode}
              autoComplete="off"
              spellCheck={false}
            />
            <TextInput
              label="Помещение"
              description="Необязательно: подпись устройства на дашборде, например «Переговорная»"
              value={room}
              onChange={(event) => {
                setRoom(event.currentTarget.value);
              }}
              error={errors.room ?? fromServer.room}
            />
            {sites.data && sites.data.length > 0 && (
              <NativeSelect
                label="Площадка"
                description="Необязательно: без площадки устройство видят только роли организации"
                data={[
                  { value: '', label: 'Не закреплять' },
                  ...sites.data.map((site) => ({ value: site.siteId, label: site.name })),
                ]}
                value={siteId}
                onChange={(event) => {
                  setSiteId(event.currentTarget.value);
                }}
                error={fromServer.siteId}
              />
            )}
            {notFound && (
              <Alert color="red" title="Устройство не привязано" role="alert">
                Проверьте серийный номер и код привязки. Если они введены верно, устройство уже привязано к другой
                организации либо привязка временно заблокирована после пяти неудачных попыток — повторите позже.
              </Alert>
            )}
            {/* 429 quota-exceeded (предел устройств тарифа) — по
                problem.quota; 409 — организация не принимает устройства,
                причина в detail. */}
            {bind.isError && !notFound && !fieldLevel && <ErrorAlert error={bind.error} title="Устройство не привязано" />}
            <Group justify="flex-end">
              <Button type="submit" loading={bind.isPending}>
                Привязать
              </Button>
            </Group>
          </Stack>
        </form>
      </Paper>
    </Stack>
  );
}
