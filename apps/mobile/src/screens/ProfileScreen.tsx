// Профиль: кто вошёл, в какой организации, push-уведомления этого
// телефона (R2.7.3), выход и удаление профиля (R2.7.4). Изменения организации, участников, правил и
// прочих каналов — в веб-клиенте: приложение покрывает функции дежурного
// (13a, раздел 9.3).
import { Linking, ScrollView, StyleSheet, Text } from 'react-native';
import { Button } from '../components.tsx';
import type { CurrentUser } from '../data.ts';
import { PushSection } from '../push/PushSection.tsx';
import { disablePush, loadDevice, saveDevice } from '../push/registration.ts';
import { useServices } from '../services.tsx';
import { colors, space } from '../theme.ts';
import { DeleteProfile } from './DeleteProfile.tsx';
import { PRIVACY_URL } from './LoginScreen.tsx';

const ROLES: Record<NonNullable<CurrentUser['orgRole']>, string> = {
  owner: 'Владелец',
  admin: 'Администратор',
  operator: 'Оператор',
  viewer: 'Наблюдатель',
};

export function ProfileScreen({ user, orgId }: { user: CurrentUser; orgId: string }) {
  const { api, auth, push } = useServices();
  // Выход отключает push этого телефона: следующий вошедший не должен
  // получать оповещения прежнего пользователя. Без связи канал остаётся
  // на сервере — запись телефона стирается в любом случае.
  const logout = async () => {
    const device = await loadDevice(push.storage, orgId);
    if (device !== undefined) {
      await disablePush(api, push.storage, device).catch(() => saveDevice(push.storage, undefined));
    }
    await auth.logout();
  };
  return (
    <ScrollView contentContainerStyle={styles.root}>
      <Text style={styles.name}>{user.displayName ?? user.email}</Text>
      <Text style={styles.line}>{user.email}</Text>
      {user.organizationName !== undefined && <Text style={styles.line}>Организация: {user.organizationName}</Text>}
      {user.orgRole !== undefined && <Text style={styles.line}>Роль: {ROLES[user.orgRole]}</Text>}
      {(user.siteGrants ?? []).map((g) => (
        <Text key={g.siteId} style={styles.line}>
          Площадка {g.siteName ?? g.siteId}
        </Text>
      ))}
      <PushSection orgId={orgId} isOwner={user.orgRole === 'owner'} />
      <Button
        title="Выйти"
        variant="secondary"
        onPress={() => {
          void logout();
        }}
      />
      <DeleteProfile />
      <Text
        accessibilityRole="link"
        onPress={() => {
          void Linking.openURL(PRIVACY_URL);
        }}
        style={styles.link}
      >
        Политика обработки персональных данных
      </Text>
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  root: { padding: space.lg },
  name: { fontSize: 20, fontWeight: '600', color: colors.text, marginBottom: space.sm },
  line: { fontSize: 15, color: colors.text, marginBottom: space.xs },
  link: { color: colors.primary, marginTop: space.xl },
});
