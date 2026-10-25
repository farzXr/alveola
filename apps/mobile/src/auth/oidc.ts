// Вход в мобильном приложении — OAuth 2.0 для нативных приложений
// (RFC 8252): код авторизации с PKCE (S256) в системном браузере
// (Custom Tabs Android через expo-web-browser), публичный клиент
// alveola-mobile без секрета. Так требует контракт (схема bearerAuth:
// «мобильное приложение — поток OAuth 2.0 с PKCE») и 05-api-contracts-overview,
// раздел 2.4: куки сессии BFF в нативном приложении неприменимы.
//
// Почему системный браузер, а не WebView: страницу входа Keycloak
// показывает браузер, пароль и код второго фактора не проходят через
// код приложения, а пользователь видит адрес и замок (RFC 8252, раздел
// 8.12). Вход через корпоративного провайдера (R1.8.3) — подсказка
// kc_idp_hint, как ссылка /login?sso= веб-клиента.
//
// Хранение: токен доступа (5 минут, accessTokenLifespan области) — только
// в памяти; токен обновления и токен личности (для выхода) — в
// expo-secure-store: значения шифруются ключом Android Keystore и не
// покидают устройство (allowBackup: false, app.config.ts). Срок жизни
// сеанса — тот же, что у веб-клиента: простой 30 минут и не более 10
// часов (ssoSessionIdleTimeout, ssoSessionMaxLifespan области); после —
// вход заново. Офлайн-токены не запрашиваются (решение R2.7.2).
import type * as AuthSessionTypes from 'expo-auth-session';

/** Токены текущего сеанса. */
export interface Tokens {
  accessToken: string;
  /** Момент истечения токена доступа, мс от эпохи. */
  expiresAt: number;
  refreshToken: string | undefined;
  idToken: string | undefined;
}

/** Ключи защищённого хранилища. Имена — только [A-Za-z0-9._-] (требование SecureStore). */
export const REFRESH_TOKEN_KEY = 'alveola.refresh_token';
export const ID_TOKEN_KEY = 'alveola.id_token';

/** Путь перенаправления после входа и выхода: схема приложения (app.config.ts) и путь. */
export const REDIRECT_URI = 'ru.alveola.mobile:/oauth2redirect';

/**
 * Запас до истечения токена доступа, при котором он обновляется заранее:
 * запрос, начатый за секунду до истечения, не должен прийти на сервер с
 * истёкшим токеном (сервер допускает расхождение часов 30 с, authn.clockSkew).
 */
export const REFRESH_MARGIN_MS = 60_000;

/** Защищённое хранилище: подмножество expo-secure-store. */
export interface SecureStorage {
  getItemAsync: (key: string) => Promise<string | null>;
  setItemAsync: (key: string, value: string) => Promise<void>;
  deleteItemAsync: (key: string) => Promise<void>;
}

/**
 * Параметры запроса авторизации — то, что задаёт вход; остальное
 * AuthRequest берёт по умолчанию. Метод PKCE — строка 'S256', а не
 * перечисление expo-auth-session: oidc.ts не загружает модуль Expo
 * (тестируется без нативных модулей), backend.ts переводит строку в
 * CodeChallengeMethod.S256.
 */
export interface AuthorizeConfig {
  clientId: string;
  redirectUri: string;
  scopes: string[];
  usePKCE: true;
  codeChallengeMethod: 'S256';
  extraParams: Record<string, string>;
}

/**
 * Операции expo-auth-session и expo-web-browser, которые нужны входу
 * (подменяются в тестах). Свойства-функции, а не методы: реализации не
 * используют this.
 */
export interface AuthBackend {
  fetchDiscovery: (issuer: string) => Promise<AuthSessionTypes.DiscoveryDocument>;
  /** Запрос авторизации в системном браузере; codeVerifier — PKCE запроса. */
  authorize: (
    config: AuthorizeConfig,
    discovery: AuthSessionTypes.DiscoveryDocument,
  ) => Promise<{ result: AuthSessionTypes.AuthSessionResult; codeVerifier: string | undefined }>;
  exchangeCode: (
    config: AuthSessionTypes.AccessTokenRequestConfig,
    discovery: AuthSessionTypes.DiscoveryDocument,
  ) => Promise<AuthSessionTypes.TokenResponse>;
  refresh: (
    config: AuthSessionTypes.RefreshTokenRequestConfig,
    discovery: AuthSessionTypes.DiscoveryDocument,
  ) => Promise<AuthSessionTypes.TokenResponse>;
  /** Открыть адрес в системном браузере и дождаться возврата на redirectUrl. */
  openAuthSession: (url: string, redirectUrl: string) => Promise<void>;
}

export interface OidcOptions {
  issuer: string;
  clientId: string;
  backend: AuthBackend;
  storage: SecureStorage;
  now?: () => number;
}

/** Вход отменён пользователем (закрыл браузер) — не ошибка, а отсутствие сеанса. */
export class LoginCancelled extends Error {
  constructor() {
    super('вход отменён');
    this.name = 'LoginCancelled';
  }
}

/**
 * Клиент OIDC приложения: вход, восстановление сеанса при запуске,
 * обновление токена доступа и выход. Обновления сериализуются: при
 * одновременных запросах API токен обновляется один раз (Keycloak с
 * revokeRefreshToken отозвал бы сеанс за повторное использование).
 */
export class OidcClient {
  private readonly issuer: string;
  private readonly clientId: string;
  private readonly backend: AuthBackend;
  private readonly storage: SecureStorage;
  private readonly now: () => number;
  private discovery: Promise<AuthSessionTypes.DiscoveryDocument> | undefined;

  constructor(o: OidcOptions) {
    this.issuer = o.issuer;
    this.clientId = o.clientId;
    this.backend = o.backend;
    this.storage = o.storage;
    this.now = o.now ?? Date.now;
  }

  /** Документ обнаружения области (кэшируется; после отказа — новая попытка). */
  private document(): Promise<AuthSessionTypes.DiscoveryDocument> {
    this.discovery ??= this.backend.fetchDiscovery(this.issuer).catch((e: unknown) => {
      this.discovery = undefined;
      throw e;
    });
    return this.discovery;
  }

  /**
   * Вход в системном браузере. idpHint — псевдоним корпоративного
   * провайдера (sso-<организация>), пусто — форма входа Keycloak.
   */
  async login(idpHint?: string): Promise<Tokens> {
    const discovery = await this.document();
    const extraParams: Record<string, string> = {};
    if (idpHint !== undefined && idpHint !== '') extraParams.kc_idp_hint = idpHint;
    const { result, codeVerifier } = await this.backend.authorize(
      {
        clientId: this.clientId,
        redirectUri: REDIRECT_URI,
        scopes: ['openid', 'profile', 'email'],
        usePKCE: true,
        // S256 — единственный метод, который принимает клиент
        // (pkce.code.challenge.method области): plain отдал бы
        // перехватчику кода и проверочное значение.
        codeChallengeMethod: 'S256',
        extraParams,
      },
      discovery,
    );
    if (result.type !== 'success') {
      if (result.type === 'error') throw new Error(result.error?.message ?? 'ошибка входа');
      throw new LoginCancelled();
    }
    const code = result.params.code;
    if (code === undefined || codeVerifier === undefined) throw new Error('ответ авторизации без кода');
    const token = await this.backend.exchangeCode(
      { clientId: this.clientId, code, redirectUri: REDIRECT_URI, extraParams: { code_verifier: codeVerifier } },
      discovery,
    );
    return this.save(token);
  }

  /**
   * Сеанс из защищённого хранилища при запуске приложения: токен
   * обновления обменивается на новый токен доступа. Нет токена или он
   * отвергнут (сеанс истёк, пользователь вышел в другом месте) —
   * undefined, нужен вход.
   */
  async restore(): Promise<Tokens | undefined> {
    const refreshToken = await this.storage.getItemAsync(REFRESH_TOKEN_KEY);
    if (refreshToken === null) return undefined;
    return this.refresh(refreshToken);
  }

  /**
   * Новый токен доступа по токену обновления. Отказ Keycloak с
   * invalid_grant — сеанса больше нет: хранилище очищается, undefined.
   * Сетевой отказ — исключение (сеанс, возможно, ещё жив).
   */
  async refresh(refreshToken: string): Promise<Tokens | undefined> {
    const discovery = await this.document();
    try {
      const token = await this.backend.refresh({ clientId: this.clientId, refreshToken }, discovery);
      return await this.save(token, refreshToken);
    } catch (e) {
      if (isInvalidGrant(e)) {
        await this.forget();
        return undefined;
      }
      throw e;
    }
  }

  /** Токен доступа истекает в пределах запаса REFRESH_MARGIN_MS. */
  expiring(tokens: Tokens): boolean {
    return tokens.expiresAt - this.now() <= REFRESH_MARGIN_MS;
  }

  /**
   * Выход: завершение сеанса Keycloak (end_session с id_token_hint — без
   * этого браузер устройства остался бы с сеансом, и следующий «Войти»
   * пропустил бы форму пароля) и очистка хранилища. Отказ сети при
   * завершении не мешает выходу на устройстве.
   */
  async logout(tokens: Tokens | undefined): Promise<void> {
    const idToken = tokens?.idToken ?? (await this.storage.getItemAsync(ID_TOKEN_KEY)) ?? undefined;
    await this.forget();
    try {
      const discovery = await this.document();
      if (discovery.endSessionEndpoint === undefined || idToken === undefined) return;
      const url = new URL(discovery.endSessionEndpoint);
      url.searchParams.set('client_id', this.clientId);
      url.searchParams.set('id_token_hint', idToken);
      url.searchParams.set('post_logout_redirect_uri', REDIRECT_URI);
      await this.backend.openAuthSession(url.toString(), REDIRECT_URI);
    } catch {
      // Сеанс Keycloak истечёт сам (простой 30 минут); на устройстве
      // токенов уже нет.
    }
  }

  private async save(token: AuthSessionTypes.TokenResponse, previousRefresh?: string): Promise<Tokens> {
    const refreshToken = token.refreshToken ?? previousRefresh;
    const tokens: Tokens = {
      accessToken: token.accessToken,
      // issuedAt — секунды; expiresIn у Keycloak есть всегда, 300 — запас
      // на случай его отсутствия (accessTokenLifespan области).
      expiresAt: (token.issuedAt + (token.expiresIn ?? 300)) * 1000,
      refreshToken,
      idToken: token.idToken,
    };
    if (refreshToken !== undefined) await this.storage.setItemAsync(REFRESH_TOKEN_KEY, refreshToken);
    if (token.idToken !== undefined) await this.storage.setItemAsync(ID_TOKEN_KEY, token.idToken);
    return tokens;
  }

  private async forget(): Promise<void> {
    await this.storage.deleteItemAsync(REFRESH_TOKEN_KEY);
    await this.storage.deleteItemAsync(ID_TOKEN_KEY);
  }
}

/** Ответ конечной точки токенов «invalid_grant» (RFC 6749, раздел 5.2). */
export function isInvalidGrant(e: unknown): boolean {
  return typeof e === 'object' && e !== null && (e as { code?: unknown }).code === 'invalid_grant';
}
