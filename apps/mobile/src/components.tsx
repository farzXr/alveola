// Общие элементы экранов: кнопка, плашка, сообщения загрузки и ошибки.
// Библиотека компонентов не подключается: экранов пять, и нескольких
// стилей React Native им достаточно; каждая библиотека — ещё нативные
// модули и обновления вместе с Expo SDK.
import { ApiError } from '@alveola/api-client';
import type { ReactNode } from 'react';
import { ActivityIndicator, Pressable, StyleSheet, Text, View } from 'react-native';
import { colors, space } from './theme.ts';

export function Button({
  title,
  onPress,
  disabled = false,
  variant = 'primary',
}: {
  title: string;
  onPress: () => void;
  disabled?: boolean;
  variant?: 'primary' | 'secondary';
}) {
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityState={{ disabled }}
      disabled={disabled}
      onPress={onPress}
      style={({ pressed }) => [
        styles.button,
        variant === 'secondary' && styles.secondary,
        (pressed || disabled) && styles.dimmed,
      ]}
    >
      <Text style={[styles.buttonText, variant === 'secondary' && styles.secondaryText]}>{title}</Text>
    </Pressable>
  );
}

export function Badge({ label, color, textColor = '#fff' }: { label: string; color: string; textColor?: string }) {
  return (
    <View style={[styles.badge, { backgroundColor: color }]}>
      <Text style={[styles.badgeText, { color: textColor }]}>{label}</Text>
    </View>
  );
}

export function Loading() {
  return (
    <View style={styles.center}>
      <ActivityIndicator accessibilityLabel="Загрузка" color={colors.primary} size="large" />
    </View>
  );
}

/**
 * Текст ошибки запроса для человека: detail ответа (RFC 9457), иначе —
 * общий. Сетевой отказ (нет связи) — отдельный текст: телефон часто вне
 * сети, и «ошибка 500» вводила бы в заблуждение.
 */
export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 403) return 'Недостаточно прав для этого действия.';
    return error.problem?.detail ?? `Сервер ответил ошибкой ${error.status}.`;
  }
  return 'Нет связи с сервером. Проверьте подключение и повторите.';
}

export function ErrorMessage({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  return (
    <View style={styles.center}>
      <Text accessibilityRole="alert" style={styles.error}>
        {errorText(error)}
      </Text>
      {onRetry !== undefined && <Button title="Повторить" variant="secondary" onPress={onRetry} />}
    </View>
  );
}

export function Card({ children, onPress, label }: { children: ReactNode; onPress?: () => void; label?: string }) {
  if (onPress === undefined) return <View style={styles.card}>{children}</View>;
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={label}
      onPress={onPress}
      style={({ pressed }) => [styles.card, pressed && styles.dimmed]}
    >
      {children}
    </Pressable>
  );
}

const styles = StyleSheet.create({
  button: {
    backgroundColor: colors.primary,
    borderRadius: 8,
    paddingVertical: space.md,
    paddingHorizontal: space.lg,
    alignItems: 'center',
    marginVertical: space.sm,
  },
  secondary: { backgroundColor: colors.surface, borderWidth: 1, borderColor: colors.primary },
  dimmed: { opacity: 0.6 },
  buttonText: { color: '#fff', fontSize: 16, fontWeight: '600' },
  secondaryText: { color: colors.primary },
  badge: { borderRadius: 4, paddingHorizontal: space.sm, paddingVertical: 2, alignSelf: 'flex-start' },
  badgeText: { fontSize: 12, fontWeight: '600' },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', padding: space.xl },
  error: { color: colors.danger, fontSize: 15, textAlign: 'center', marginBottom: space.md },
  card: {
    backgroundColor: colors.surface,
    borderRadius: 8,
    borderWidth: 1,
    borderColor: colors.border,
    padding: space.md,
    marginHorizontal: space.lg,
    marginVertical: space.xs,
  },
});
