// Предпочтения оповещений (US-604; FR-28, FR-30, FR-30a): какими каналами
// приходят оповещения о тревогах и окно «Не беспокоить».
//
// Форма редактирует копию настроек, прочитанных с версией; «Сохранить»
// отправляет их целиком с If-Match. На 412 настройки перечитываются, и
// экран говорит, что они изменились в другом окне; 400 (канал без
// подтверждённого контакта) и 422 — detail сервера. Канал критических в
// окне тишины выбирается из перечня — значения «не доставлять» нет:
// критические тревоги приходят всегда (FR-30a).
import { ApiError, fieldErrors } from '@alveola/api-client';
import { Alert, Button, Checkbox, Group, Loader, NativeSelect, Paper, Stack, Switch, Text, TextInput, Title } from '@mantine/core';
import { useState } from 'react';
import { errorMessage } from '../errors.ts';
import {
  PREFERENCE_CHANNELS,
  SELECTABLE_CHANNELS,
  timezones,
  usePreferences,
  useSavePreferences,
  type PreferenceChannel,
  type Preferences,
} from '../preferences.ts';
import { ErrorAlert } from './ErrorAlert.tsx';

interface FormProps {
  orgId: string;
  initial: Preferences;
  etag: string;
  onSaved: () => void;
  onStale: () => void;
}

// Форма — по версии (key у вызывающего): сохранённые настройки приходят с
// новой версией, и форма пересоздаётся из них.
function PreferencesForm({ orgId, initial, etag, onSaved, onStale }: FormProps) {
  const save = useSavePreferences(orgId);
  const [channels, setChannels] = useState<PreferenceChannel[]>(initial.channels);
  const [dnd, setDnd] = useState(initial.doNotDisturb != null);
  const [from, setFrom] = useState(initial.doNotDisturb?.from ?? '22:00');
  const [to, setTo] = useState(initial.doNotDisturb?.to ?? '07:00');
  const [timezone, setTimezone] = useState(initial.doNotDisturb?.timezone ?? timezones()[0] ?? 'Europe/Moscow');
  const [critical, setCritical] = useState<PreferenceChannel>(initial.criticalChannelDuringDnd);
  const errors = fieldErrors(save.error);

  const submit = () => {
    save.mutate(
      {
        etag,
        body: {
          channels: SELECTABLE_CHANNELS.filter((c) => channels.includes(c)),
          doNotDisturb: dnd ? { from, to, timezone } : null,
          criticalChannelDuringDnd: critical,
        },
      },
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
      <Checkbox.Group
        label="Каналы оповещений о тревогах"
        description="Push работает, если в этом разделе подтверждена подписка браузера."
        value={channels}
        onChange={(v) => {
          setChannels(v);
        }}
      >
        <Group mt="xs">
          {SELECTABLE_CHANNELS.map((c) => (
            <Checkbox key={c} value={c} label={PREFERENCE_CHANNELS[c]} />
          ))}
        </Group>
      </Checkbox.Group>
      <Switch
        label="Не беспокоить"
        description="В это время приходят только критические тревоги — выбранным ниже каналом."
        checked={dnd}
        onChange={(e) => {
          setDnd(e.currentTarget.checked);
        }}
      />
      {dnd && (
        <Group align="flex-start">
          <TextInput
            label="С"
            placeholder="22:00"
            value={from}
            error={errors['doNotDisturb/from']}
            onChange={(e) => {
              setFrom(e.currentTarget.value);
            }}
          />
          <TextInput
            label="До"
            placeholder="07:00"
            value={to}
            error={errors['doNotDisturb/to']}
            onChange={(e) => {
              setTo(e.currentTarget.value);
            }}
          />
          <NativeSelect
            label="Часовой пояс"
            data={timezones()}
            value={timezone}
            error={errors['doNotDisturb/timezone']}
            onChange={(e) => {
              setTimezone(e.currentTarget.value);
            }}
          />
        </Group>
      )}
      {dnd && (
        <NativeSelect
          label="Критические тревоги в это время"
          description="Критические тревоги приходят всегда: выберите, каким каналом."
          data={SELECTABLE_CHANNELS.map((c) => ({ value: c, label: PREFERENCE_CHANNELS[c] }))}
          value={critical}
          onChange={(e) => {
            const v = e.currentTarget.value;
            if (v === 'email' || v === 'push' || v === 'sms') setCritical(v);
          }}
        />
      )}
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

export function PreferencesSection({ orgId }: { orgId: string }) {
  const prefs = usePreferences(orgId);
  const [stale, setStale] = useState(false);
  const [saved, setSaved] = useState(false);

  return (
    <Paper withBorder p="md">
      <Stack>
        <Title order={3}>Каналы и «Не беспокоить»</Title>
        {stale && (
          <Alert color="yellow" title="Настройки изменены в другом окне" role="alert">
            Ниже — текущие настройки. Повторите изменение.
          </Alert>
        )}
        {prefs.isPending && <Loader aria-label="Загрузка настроек" />}
        {prefs.isError && <ErrorAlert error={prefs.error} title="Не удалось загрузить настройки" />}
        {prefs.data && (
          <PreferencesForm
            key={prefs.data.etag}
            orgId={orgId}
            initial={prefs.data.preferences}
            etag={prefs.data.etag}
            onSaved={() => {
              setStale(false);
              setSaved(true);
            }}
            onStale={() => {
              setSaved(false);
              setStale(true);
              void prefs.refetch();
            }}
          />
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
