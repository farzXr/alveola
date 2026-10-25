// Состояние сеанса приложения поверх OidcClient: восстановление при
// запуске, вход, выход, выдача токена доступа запросам API. Без React —
// экраны подписываются на состояние через useSyncExternalStore
// (services.tsx), а клиент API берёт токен через accessToken().
import { LoginCancelled, type OidcClient, type Tokens } from './oidc.ts';

export type SessionStatus = 'restoring' | 'signedOut' | 'signedIn';

export interface SessionState {
  status: SessionStatus;
  /** Сообщение для экрана входа: почему сеанс завершён или вход не удался. */
  message?: string;
}

/** Сообщение экрана входа после истечения сеанса. */
export const SESSION_EXPIRED = 'Сеанс завершён. Войдите снова.';
/** Сообщение экрана входа при отказе сети или Keycloak. */
export const LOGIN_FAILED = 'Не удалось войти: нет связи с сервером входа. Повторите попытку.';

export class AuthManager {
  private tokens: Tokens | undefined;
  private state: SessionState = { status: 'restoring' };
  private readonly listeners = new Set<() => void>();
  private refreshing: Promise<Tokens | undefined> | undefined;

  constructor(private readonly oidc: OidcClient) {}

  getState = (): SessionState => this.state;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  private set(state: SessionState): void {
    this.state = state;
    for (const l of this.listeners) l();
  }

  /**
   * Восстановление сеанса при запуске. Сетевой отказ — экран входа с
   * сообщением: токен обновления остаётся в хранилище, и следующий запуск
   * (или вход) попробует снова.
   */
  async restore(): Promise<void> {
    try {
      this.tokens = await this.oidc.restore();
      this.set(this.tokens ? { status: 'signedIn' } : { status: 'signedOut' });
    } catch {
      this.set({ status: 'signedOut', message: LOGIN_FAILED });
    }
  }

  async login(idpHint?: string): Promise<void> {
    try {
      this.tokens = await this.oidc.login(idpHint);
      this.set({ status: 'signedIn' });
    } catch (e) {
      this.set(e instanceof LoginCancelled ? { status: 'signedOut' } : { status: 'signedOut', message: LOGIN_FAILED });
    }
  }

  async logout(): Promise<void> {
    const tokens = this.tokens;
    this.tokens = undefined;
    this.set({ status: 'signedOut' });
    await this.oidc.logout(tokens);
  }

  /**
   * Токен доступа для запроса API; при истечении — обновляется
   * (одновременные запросы ждут одного обновления). Сеанса нет —
   * undefined, состояние переходит в signedOut с сообщением.
   */
  async accessToken(): Promise<string | undefined> {
    const tokens = this.tokens;
    if (tokens === undefined) return undefined;
    if (!this.oidc.expiring(tokens)) return tokens.accessToken;
    if (tokens.refreshToken === undefined) {
      this.expire();
      return undefined;
    }
    const refreshToken = tokens.refreshToken;
    this.refreshing ??= this.oidc.refresh(refreshToken).finally(() => {
      this.refreshing = undefined;
    });
    const next = await this.refreshing;
    if (next === undefined) {
      this.expire();
      return undefined;
    }
    this.tokens = next;
    return next.accessToken;
  }

  /**
   * Сервер ответил 401: токен отвергнут (сеанс завершён в Keycloak,
   * учётная запись отключена). Повторять запрос с тем же сеансом
   * бессмысленно — экран входа.
   */
  expire(): void {
    if (this.state.status !== 'signedIn') return;
    this.tokens = undefined;
    this.set({ status: 'signedOut', message: SESSION_EXPIRED });
  }
}
