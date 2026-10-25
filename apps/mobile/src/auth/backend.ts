// Реализация AuthBackend и SecureStorage на модулях Expo. Отдельный
// файл, чтобы oidc.ts проверялся тестами без нативных модулей.
import * as AuthSession from 'expo-auth-session';
import * as SecureStore from 'expo-secure-store';
import * as WebBrowser from 'expo-web-browser';
import type { AuthBackend, SecureStorage } from './oidc.ts';

export const expoAuthBackend: AuthBackend = {
  fetchDiscovery: (issuer) => AuthSession.fetchDiscoveryAsync(issuer),
  async authorize(config, discovery) {
    const request = new AuthSession.AuthRequest({
      clientId: config.clientId,
      redirectUri: config.redirectUri,
      scopes: config.scopes,
      usePKCE: config.usePKCE,
      codeChallengeMethod: AuthSession.CodeChallengeMethod.S256,
      extraParams: config.extraParams,
    });
    // Custom Tabs вместо отдельного браузера: пользователь остаётся в
    // приложении, а куки и пароль — в браузере, не в приложении.
    const result = await request.promptAsync(discovery, { createTask: false });
    return { result, codeVerifier: request.codeVerifier };
  },
  exchangeCode: (config, discovery) => AuthSession.exchangeCodeAsync(config, discovery),
  refresh: (config, discovery) => AuthSession.refreshAsync(config, discovery),
  async openAuthSession(url, redirectUrl) {
    await WebBrowser.openAuthSessionAsync(url, redirectUrl);
  },
};

// На Android значения шифруются ключом AES из Android Keystore
// (expo-secure-store); параметр keychainAccessible относится только к iOS
// и не задаётся — сборки iOS нет (ОВ-5).
export const secureStorage: SecureStorage = {
  getItemAsync: (key) => SecureStore.getItemAsync(key),
  setItemAsync: (key, value) => SecureStore.setItemAsync(key, value),
  deleteItemAsync: (key) => SecureStore.deleteItemAsync(key),
};
