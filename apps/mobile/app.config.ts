// Конфигурация приложения Expo (R2.7.2). Динамическая (app.config.ts, а
// не app.json): адреса API и Keycloak и номер сборки задаются
// переменными окружения сборки, а не правкой файла.
//
// Переменные (все необязательны; без них — промышленные адреса):
//   ALVEOLA_API_URL        — клиентский API, по умолчанию
//                            https://api.alveola.ru/api/v1 (servers контракта);
//   ALVEOLA_OIDC_ISSUER    — издатель области клиентов Keycloak, по
//                            умолчанию https://auth.alveola.ru/realms/alveola
//                            (KC_HOSTNAME deploy/prod);
//   ALVEOLA_OIDC_CLIENT_ID — публичный клиент приложения, alveola-mobile
//                            (deploy/keycloak/alveola-realm.json);
//   ALVEOLA_VERSION_CODE   — versionCode Android, целое, растёт с каждой
//                            выкладкой в магазин (R2.7.4: номер прогона
//                            задания mobile-release);
//   ALVEOLA_VERSION_NAME   — версия для людей X.Y.Z (versionName), по
//                            умолчанию 1.0.0 (R2.7.4);
//   ALVEOLA_RUSTORE_PROJECT_ID — проект RuStore Push (R2.7.3): задан —
//                            сборка с SDK RuStore (plugins/withRuStorePush.js),
//                            пусто — без него, только FCM;
//   ALVEOLA_GOOGLE_SERVICES_FILE — путь к google-services.json проекта
//                            Firebase (R2.7.3, FCM); пусто — FCM в сборке
//                            не настроен, токен FCM не выдаётся.
//                            Оба значения — идентификаторы проектов, не
//                            секреты, но файл Firebase в репозиторий не
//                            кладётся: он свой у каждого окружения.
//
// Стенд dev (make up, make run) с эмулятора или телефона по USB:
// `adb reverse tcp:8000 tcp:8000` и `adb reverse tcp:8180 tcp:8180`, затем
// ALVEOLA_API_URL=http://localhost:8000/api/v1 и
// ALVEOLA_OIDC_ISSUER=http://localhost:8180/realms/alveola. Не 10.0.2.2:
// Keycloak dev выводит издателя из адреса запроса, и токен с издателем
// 10.0.2.2 сервер (oidc.issuer_url — localhost) отверг бы. Открытый HTTP
// разрешён только отладочной сборке (манифест debug шаблона Expo).
import type { ConfigContext, ExpoConfig } from 'expo/config';

// Переменные окружения сборки. Явный тип: глобальные объявления Expo
// (expo-modules-core) дают process.env с индексом any.
const env: Record<string, string | undefined> = process.env;

/** Идентификатор приложения Android и схема перенаправления OAuth (RFC 8252, раздел 7.1). */
export const APPLICATION_ID = 'ru.alveola.mobile';

function versionName(): string {
  const raw = env.ALVEOLA_VERSION_NAME;
  if (raw === undefined || raw === '') return '1.0.0';
  if (!/^\d+\.\d+\.\d+$/.test(raw)) {
    throw new Error(`ALVEOLA_VERSION_NAME — X.Y.Z, получено «${raw}»`);
  }
  return raw;
}

function versionCode(): number {
  const raw = env.ALVEOLA_VERSION_CODE;
  if (raw === undefined || raw === '') return 1;
  const n = Number(raw);
  if (!Number.isInteger(n) || n < 1) {
    throw new Error(`ALVEOLA_VERSION_CODE должен быть целым ≥ 1, получено «${raw}»`);
  }
  return n;
}

export default ({ config }: ConfigContext): ExpoConfig => ({
  ...config,
  name: 'Alveola',
  slug: 'alveola',
  // Версия для людей; versionCode — для магазина.
  version: versionName(),
  orientation: 'portrait',
  icon: './assets/icon.png',
  // Схема перенаправления после входа: обратное доменное имя
  // разработчика (RFC 8252, раздел 7.1), а не короткое «alveola://» —
  // короткую схему может зарегистрировать любое другое приложение.
  scheme: APPLICATION_ID,
  // Цвет приложения в списке недавних задач Android — основной цвет
  // интерфейса. Заставка — системная (Android 12+: значок на фоне);
  // отдельный модуль expo-splash-screen не подключается: SDK 58 убрал
  // ключ splash из app.config, а своя картинка заставки ничего не
  // сообщает пользователю.
  primaryColor: '#1c7ed6',
  android: {
    package: APPLICATION_ID,
    versionCode: versionCode(),
    adaptiveIcon: {
      foregroundImage: './assets/android-icon-foreground.png',
      backgroundColor: '#1c7ed6',
      monochromeImage: './assets/android-icon-monochrome.png',
    },
    // Резервные копии Android (Auto Backup) не берут данные
    // приложения: токен обновления в защищённом хранилище привязан к
    // ключу Keystore устройства и на другом устройстве всё равно не
    // расшифруется, а прочие данные восстанавливать незачем.
    allowBackup: false,
    // FCM (R2.7.3): файл проекта Firebase из переменной сборки.
    ...(env.ALVEOLA_GOOGLE_SERVICES_FILE ? { googleServicesFile: env.ALVEOLA_GOOGLE_SERVICES_FILE } : {}),
    // Только то, что нужно: сеть и показ уведомлений (Android 13+,
    // запрашивается при включении push, R2.7.3).
    permissions: ['android.permission.INTERNET', 'android.permission.POST_NOTIFICATIONS'],
    // Разрешения, которые добавляют шаблон и библиотеки, а приложению они
    // не нужны (R2.7.4: декларация разрешений в магазинах):
    // SYSTEM_ALERT_WINDOW — манифест шаблона Expo (окна поверх других —
    // для меню разработчика); биометрия — androidx.biometric модуля
    // expo-secure-store (вход по отпечатку не используется); Install
    // Referrer — библиотека com.android.installreferrer (источник установки
    // из Google Play не читается).
    blockedPermissions: [
      'android.permission.READ_EXTERNAL_STORAGE',
      'android.permission.WRITE_EXTERNAL_STORAGE',
      'android.permission.SYSTEM_ALERT_WINDOW',
      'android.permission.USE_BIOMETRIC',
      'android.permission.USE_FINGERPRINT',
      'com.google.android.finsky.permission.BIND_GET_INSTALL_REFERRER_SERVICE',
    ],
  },
  // iOS не собирается до положительного ответа Apple Developer Program
  // (ОВ-5, R1.0.4): поддерживаемый режим для iOS — PWA.
  platforms: ['android'],
  plugins: [
    'expo-secure-store',
    'expo-web-browser',
    // Уведомления (R2.7.3): канал Android по умолчанию — alerts, тот же,
    // что задаёт сервер в сообщениях FCM и RuStore (adapter/push).
    ['expo-notifications', { defaultChannel: 'alerts', color: '#1c7ed6' }],
    ['./plugins/withRuStorePush.js', { projectId: env.ALVEOLA_RUSTORE_PROJECT_ID }],
    // Подпись выпуска ключом из ALVEOLA_SIGNING_* (R2.7.4); без ключа
    // assembleRelease и bundleRelease останавливаются.
    './plugins/withReleaseSigning.js',
  ],
  extra: {
    apiBaseUrl: env.ALVEOLA_API_URL ?? 'https://api.alveola.ru/api/v1',
    oidcIssuer: env.ALVEOLA_OIDC_ISSUER ?? 'https://auth.alveola.ru/realms/alveola',
    oidcClientId: env.ALVEOLA_OIDC_CLIENT_ID ?? 'alveola-mobile',
  },
});
