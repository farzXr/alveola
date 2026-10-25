// Экран входа: «Войти» открывает страницу входа Keycloak в системном
// браузере (PKCE, src/auth/oidc.ts). Сотрудник организации с
// корпоративным входом (R1.8.3) вводит код входа организации — псевдоним
// провайдера, тот же, что в ссылке /login?sso=… веб-клиента.
import { useState } from 'react';
import { Linking, StyleSheet, Text, TextInput, View } from 'react-native';
import { Button } from '../components.tsx';
import { useServices, useSession } from '../services.tsx';
import { colors, space } from '../theme.ts';

/** Политика обработки персональных данных (R1.8.6, deploy/keycloak/README.md). */
export const PRIVACY_URL = 'https://alveola.ru/privacy';

export function LoginScreen() {
  const { auth } = useServices();
  const session = useSession();
  const [busy, setBusy] = useState(false);
  const [sso, setSso] = useState(false);
  const [alias, setAlias] = useState('');

  const login = (hint?: string) => {
    setBusy(true);
    void auth.login(hint).finally(() => {
      setBusy(false);
    });
  };

  return (
    <View style={styles.root}>
      <Text style={styles.title}>Alveola</Text>
      <Text style={styles.subtitle}>Мониторинг качества воздуха</Text>
      {session.message !== undefined && (
        <Text accessibilityRole="alert" style={styles.message}>
          {session.message}
        </Text>
      )}
      <Button
        title="Войти"
        disabled={busy}
        onPress={() => {
          login();
        }}
      />
      {sso ? (
        <View>
          <TextInput
            accessibilityLabel="Код входа организации"
            autoCapitalize="none"
            autoCorrect={false}
            onChangeText={setAlias}
            placeholder="sso-…"
            style={styles.input}
            value={alias}
          />
          <Button
            title="Войти через организацию"
            variant="secondary"
            disabled={busy || alias.trim() === ''}
            onPress={() => {
              login(alias.trim());
            }}
          />
        </View>
      ) : (
        <Button
          title="Корпоративный вход"
          variant="secondary"
          onPress={() => {
            setSso(true);
          }}
        />
      )}
      <Text
        accessibilityRole="link"
        onPress={() => {
          void Linking.openURL(PRIVACY_URL);
        }}
        style={styles.link}
      >
        Политика обработки персональных данных
      </Text>
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1, justifyContent: 'center', padding: space.xl, backgroundColor: colors.background },
  title: { fontSize: 32, fontWeight: '700', color: colors.primary, textAlign: 'center' },
  subtitle: { fontSize: 16, color: colors.muted, textAlign: 'center', marginBottom: space.xl },
  message: { color: colors.danger, textAlign: 'center', marginBottom: space.md },
  input: {
    borderWidth: 1,
    borderColor: colors.border,
    borderRadius: 8,
    padding: space.md,
    backgroundColor: colors.surface,
    marginTop: space.sm,
  },
  link: { color: colors.primary, textAlign: 'center', marginTop: space.xl },
});
