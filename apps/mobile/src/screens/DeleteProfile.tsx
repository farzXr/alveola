// Удаление своего профиля из приложения (R2.7.4): Google Play требует от
// приложения, в котором можно завести учётную запись (страница входа
// Keycloak предлагает регистрацию), пути удаления учётной записи внутри
// приложения (User Data policy, Account Deletion Requirement). Операция —
// deleteOwnProfile (DELETE /me, FR-48a): в той же транзакции пользователь
// покидает организацию, учётная запись отключается, сессии завершаются,
// профиль обезличивается, каналы отзываются; единственному владельцу —
// 409 с пояснением сервера (FR-50).
import { unwrap } from '@alveola/api-client';
import { useMutation } from '@tanstack/react-query';
import { useState } from 'react';
import { Modal, ScrollView, StyleSheet, Text } from 'react-native';
import { Button, errorText } from '../components.tsx';
import { saveDevice } from '../push/registration.ts';
import { useServices } from '../services.tsx';
import { colors, space } from '../theme.ts';

export function DeleteProfile() {
  const { api, auth, push } = useServices();
  const [confirm, setConfirm] = useState(false);
  const remove = useMutation({
    mutationFn: async () => {
      await unwrap(api.DELETE('/me', {}));
      // Канал push телефона сервер отозвал вместе с остальными; запись
      // телефона и токены стираются, приложение — на экране входа.
      await saveDevice(push.storage, undefined);
      await auth.logout();
    },
  });
  return (
    <>
      <Button
        title="Удалить профиль"
        variant="secondary"
        disabled={remove.isPending}
        onPress={() => {
          setConfirm(true);
        }}
      />
      {remove.isError && (
        <Text accessibilityRole="alert" style={styles.error}>
          {errorText(remove.error)}
        </Text>
      )}
      <Modal
        visible={confirm}
        animationType="slide"
        onRequestClose={() => {
          setConfirm(false);
        }}
      >
        <ScrollView contentContainerStyle={styles.modal}>
          <Text style={styles.title}>Удалить профиль?</Text>
          <Text style={styles.text}>
            Вы покинете организацию, учётная запись будет отключена и затем удалена, профиль — обезличен, каналы
            оповещений — отозваны. Отменить удаление нельзя.
          </Text>
          <Text style={styles.muted}>Заявка исполняется в течение 30 дней.</Text>
          <Button
            title="Удалить профиль"
            onPress={() => {
              setConfirm(false);
              remove.mutate();
            }}
          />
          <Button
            title="Отмена"
            variant="secondary"
            onPress={() => {
              setConfirm(false);
            }}
          />
        </ScrollView>
      </Modal>
    </>
  );
}

const styles = StyleSheet.create({
  modal: { padding: space.xl, gap: space.md },
  title: { fontSize: 20, fontWeight: '600', color: colors.text },
  text: { fontSize: 15, color: colors.text },
  muted: { fontSize: 14, color: colors.muted },
  error: { fontSize: 14, color: colors.danger, marginTop: space.sm },
});
