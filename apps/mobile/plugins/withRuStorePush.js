// Плагин конфигурации Expo: RuStore Push (R2.7.3). Нативный проект — вывод
// expo prebuild (CNG), поэтому подключение SDK описано здесь, а не правкой
// каталога android/.
//
// projectId — идентификатор проекта push в консоли RuStore
// (ALVEOLA_RUSTORE_PROJECT_ID при сборке, app.config.ts). Пусто — плагин
// ничего не делает: локальный модуль modules/alveola-push собирается с
// заглушкой, и приложение регистрирует только токен FCM. Задан:
//   1. gradle.properties: alveola.rustore=true — модуль собирается с
//      исходниками src/rustore (SDK ru.rustore.sdk:pushclient и служба
//      сообщений);
//   2. build.gradle проекта: репозиторий SDK RuStore во всех проектах —
//      зависимости SDK разрешаются и в модуле app;
//   3. манифест: meta-data ru.rustore.sdk.pushclient.project_id
//      (автоинициализация SDK) и канал уведомлений по умолчанию alerts —
//      тот же, что у FCM (adapter/push.AndroidChannelID сервера); канал
//      создаёт приложение (src/push/transport.ts, prepareNotifications).
// https://www.rustore.ru/help/sdk/push-notifications/kotlin-java/7-5-0
const { AndroidConfig, withAndroidManifest, withGradleProperties, withProjectBuildGradle } = require('expo/config-plugins');

const REPOSITORY = 'https://nexus-external.rustore.ru/repository/maven-rustore-exposed/';
const PROPERTY = 'alveola.rustore';

function setProperty(properties, key, value) {
  const existing = properties.find((p) => p.type === 'property' && p.key === key);
  if (existing) existing.value = value;
  else properties.push({ type: 'property', key, value });
}

/** @type {import('expo/config-plugins').ConfigPlugin<{ projectId?: string }>} */
module.exports = function withRuStorePush(config, { projectId } = {}) {
  if (!projectId) return config;
  config = withGradleProperties(config, (c) => {
    setProperty(c.modResults, PROPERTY, 'true');
    return c;
  });
  config = withProjectBuildGradle(config, (c) => {
    if (c.modResults.contents.includes(REPOSITORY)) return c;
    const anchor = "maven { url 'https://www.jitpack.io' }";
    if (!c.modResults.contents.includes(anchor)) {
      throw new Error('withRuStorePush: в build.gradle проекта не найден блок allprojects.repositories шаблона Expo');
    }
    c.modResults.contents = c.modResults.contents.replace(anchor, `${anchor}\n    maven { url '${REPOSITORY}' }`);
    return c;
  });
  return withAndroidManifest(config, (c) => {
    const app = AndroidConfig.Manifest.getMainApplicationOrThrow(c.modResults);
    AndroidConfig.Manifest.addMetaDataItemToMainApplication(app, 'ru.rustore.sdk.pushclient.project_id', projectId);
    AndroidConfig.Manifest.addMetaDataItemToMainApplication(
      app,
      'ru.rustore.sdk.pushclient.default_notification_channel_id',
      'alerts',
    );
    return c;
  });
};
