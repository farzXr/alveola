// Корень приложения: службы (сеанс, клиент API), TanStack Query и выбор
// экрана по состоянию сеанса — восстановление, вход, основная часть.
import { QueryClient, QueryClientProvider, focusManager } from '@tanstack/react-query';
import { StatusBar } from 'expo-status-bar';
import { useEffect, useState } from 'react';
import { AppState, Pressable, StyleSheet, Text, View } from 'react-native';
import { SafeAreaProvider, SafeAreaView } from 'react-native-safe-area-context';
import { createMobileApi } from './api.ts';
import { expoAuthBackend, secureStorage } from './auth/backend.ts';
import { AuthManager } from './auth/manager.ts';
import { OidcClient } from './auth/oidc.ts';
import { ErrorMessage, Loading } from './components.tsx';
import { loadConfig } from './config.ts';
import { useMe, type CurrentUser } from './data.ts';
import { NavigationProvider, useNavigation, type Tab } from './navigation.tsx';
import { AlertScreen } from './screens/AlertScreen.tsx';
import { AlertsScreen } from './screens/AlertsScreen.tsx';
import { DashboardScreen } from './screens/DashboardScreen.tsx';
import { DeviceScreen } from './screens/DeviceScreen.tsx';
import { LoginScreen } from './screens/LoginScreen.tsx';
import { PushListener } from './push/PushListener.tsx';
import { fcmTransport, prepareNotifications, requestNotificationPermission, ruStoreTransport } from './push/transport.ts';
import { ProfileScreen } from './screens/ProfileScreen.tsx';
import { ServicesProvider, useServices, useSession, type Services } from './services.tsx';
import { colors, space } from './theme.ts';

/** Службы приложения на модулях Expo; тесты собирают свои (src/test/render.tsx). */
export function createServices(): Services {
  const config = loadConfig();
  const oidc = new OidcClient({
    issuer: config.oidcIssuer,
    clientId: config.oidcClientId,
    backend: expoAuthBackend,
    storage: secureStorage,
  });
  const auth = new AuthManager(oidc);
  return {
    auth,
    api: createMobileApi({ baseUrl: config.apiBaseUrl, auth }),
    push: {
      // Порядок — резидентность (10d/05): RuStore Push раньше FCM.
      transports: [ruStoreTransport(), fcmTransport()],
      storage: secureStorage,
      requestPermission: requestNotificationPermission,
      prepare: prepareNotifications,
    },
  };
}

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      // 4xx повтором не исправить; сетевой отказ — одна повторная попытка.
      queries: { retry: (count, error) => count < 1 && !('status' in error) },
      mutations: { retry: false },
    },
  });
}

// TanStack Query в React Native не знает о фокусе окна: приложение,
// вернувшееся из фона, обновляет данные, а в фоне не опрашивает.
focusManager.setEventListener((setFocused) => {
  const sub = AppState.addEventListener('change', (state) => {
    setFocused(state === 'active');
  });
  return () => {
    sub.remove();
  };
});

export function App() {
  const [services] = useState(createServices);
  const [queryClient] = useState(createQueryClient);
  return (
    <SafeAreaProvider>
      <StatusBar style="dark" />
      <QueryClientProvider client={queryClient}>
        <ServicesProvider services={services}>
          <Root />
        </ServicesProvider>
      </QueryClientProvider>
    </SafeAreaProvider>
  );
}

export function Root() {
  const { auth } = useServices();
  const session = useSession();
  useEffect(() => {
    void auth.restore();
  }, [auth]);
  return (
    <SafeAreaView style={styles.root}>
      {session.status === 'restoring' ? <Loading /> : session.status === 'signedOut' ? <LoginScreen /> : <Signed />}
    </SafeAreaView>
  );
}

function Signed() {
  const me = useMe();
  if (me.isPending) return <Loading />;
  if (me.isError) return <ErrorMessage error={me.error} onRetry={() => void me.refetch()} />;
  const user = me.data;
  if (user.organizationId === undefined) {
    // Регистрация организации и приём приглашения — в веб-клиенте (US-101):
    // в приложении им нет экрана.
    return (
      <View style={styles.notice}>
        <Text style={styles.noticeText}>
          Учётная запись пока не состоит в организации. Зарегистрируйте организацию или примите приглашение в
          веб-клиенте Alveola, затем войдите снова.
        </Text>
      </View>
    );
  }
  return (
    <NavigationProvider>
      <Main user={user} orgId={user.organizationId} />
    </NavigationProvider>
  );
}

const TABS: { tab: Tab; label: string }[] = [
  { tab: 'dashboard', label: 'Показания' },
  { tab: 'alerts', label: 'Тревоги' },
  { tab: 'profile', label: 'Профиль' },
];

function Main({ user, orgId }: { user: CurrentUser; orgId: string }) {
  const nav = useNavigation();
  const route = nav.route;
  let screen;
  if (route?.name === 'device') {
    screen = <DeviceScreen orgId={orgId} deviceId={route.deviceId} title={route.title} />;
  } else if (route?.name === 'alert') {
    screen = <AlertScreen orgId={orgId} alertId={route.alertId} />;
  } else if (nav.tab === 'alerts') {
    screen = <AlertsScreen orgId={orgId} />;
  } else if (nav.tab === 'profile') {
    screen = <ProfileScreen user={user} orgId={orgId} />;
  } else {
    screen = <DashboardScreen orgId={orgId} />;
  }
  return (
    <View style={styles.root}>
      <PushListener orgId={orgId} />
      {route !== undefined && (
        <Pressable accessibilityRole="button" onPress={() => nav.back()} style={styles.back}>
          <Text style={styles.backText}>‹ Назад</Text>
        </Pressable>
      )}
      <View style={styles.content}>{screen}</View>
      <View accessibilityRole="tablist" style={styles.tabs}>
        {TABS.map(({ tab, label }) => (
          <Pressable
            key={tab}
            accessibilityRole="tab"
            accessibilityState={{ selected: nav.tab === tab && route === undefined }}
            onPress={() => {
              nav.selectTab(tab);
            }}
            style={styles.tab}
          >
            <Text style={[styles.tabText, nav.tab === tab && styles.tabActive]}>{label}</Text>
          </Pressable>
        ))}
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1, backgroundColor: colors.background },
  content: { flex: 1 },
  back: { paddingHorizontal: space.lg, paddingVertical: space.md },
  backText: { color: colors.primary, fontSize: 16 },
  tabs: {
    flexDirection: 'row',
    borderTopWidth: StyleSheet.hairlineWidth,
    borderTopColor: colors.border,
    backgroundColor: colors.surface,
  },
  tab: { flex: 1, alignItems: 'center', paddingVertical: space.md },
  tabText: { color: colors.muted, fontSize: 14 },
  tabActive: { color: colors.primary, fontWeight: '600' },
  notice: { flex: 1, justifyContent: 'center', padding: space.xl },
  noticeText: { fontSize: 16, color: colors.text, textAlign: 'center' },
});
