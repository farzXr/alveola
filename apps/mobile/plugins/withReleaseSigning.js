// Плагин конфигурации Expo: подпись выпускной сборки (R2.7.4). Шаблон
// нативного проекта Expo подписывает release отладочным ключом
// (debug.keystore с паролем «android» — общий у всех проектов на React
// Native), и такую сборку магазин принял бы, а обновить её потом своим
// ключом было бы нельзя. Плагин:
//   1. добавляет signingConfigs.release, который читает хранилище ключей
//      и пароли из переменных окружения во время сборки Gradle — в
//      нативный проект (вывод expo prebuild) ничего секретного не
//      попадает;
//   2. переключает buildTypes.release на этот signingConfig;
//   3. останавливает выпускную сборку (assembleRelease, bundleRelease) без
//      всех четырёх переменных — с объяснением, а не отладочной подписью.
//
// Переменные (задаёт задание mobile-release конвейера из секретов
// окружения GitHub mobile-release; локально — только для проверки на
// временном ключе, раздел 3 документа R2.7.4):
//   ALVEOLA_SIGNING_STORE_FILE     — путь к хранилищу ключей (PKCS12/JKS);
//   ALVEOLA_SIGNING_STORE_PASSWORD — пароль хранилища;
//   ALVEOLA_SIGNING_KEY_ALIAS      — псевдоним ключа;
//   ALVEOLA_SIGNING_KEY_PASSWORD   — пароль ключа.
// Какой ключ — решает вызывающий: APK для RuStore и прямой установки —
// ключом подписи приложения, AAB для Google Play — ключом загрузки.
// https://developer.android.com/studio/publish/app-signing#sign-auto
const { withAppBuildGradle } = require('expo/config-plugins');

const MARK = 'alveola: подпись выпуска (plugins/withReleaseSigning.js)';
const VARS = [
  'ALVEOLA_SIGNING_STORE_FILE',
  'ALVEOLA_SIGNING_STORE_PASSWORD',
  'ALVEOLA_SIGNING_KEY_ALIAS',
  'ALVEOLA_SIGNING_KEY_PASSWORD',
];

// Конец блока signingConfigs.debug шаблона Expo.
const DEBUG_END = /(signingConfigs \{\n\s*debug \{[^}]*keyPassword 'android'\n(\s*)\}\n)/;
// signingConfig в buildTypes.release шаблона; комментарий шаблона над ним
// («Caution! In production, you need to generate your own keystore»)
// заменяется отметкой плагина.
const RELEASE_SIGNING = /(release \{\n)(?:[ \t]*\/\/[^\n]*\n)*([ \t]*)signingConfig signingConfigs\.debug/;

/** @param {string} indent */
const RELEASE_CONFIG = (indent) => `${indent}release {
${indent}    // ${MARK}
${indent}    def storePath = System.getenv('ALVEOLA_SIGNING_STORE_FILE')
${indent}    if (storePath) {
${indent}        storeFile file(storePath)
${indent}        storePassword System.getenv('ALVEOLA_SIGNING_STORE_PASSWORD')
${indent}        keyAlias System.getenv('ALVEOLA_SIGNING_KEY_ALIAS')
${indent}        keyPassword System.getenv('ALVEOLA_SIGNING_KEY_PASSWORD')
${indent}    }
${indent}}
`;

const GUARD = `
// ${MARK}: выпуск без ключа не собирается.
gradle.taskGraph.whenReady { graph ->
    def release = graph.allTasks.any { it.project == project && it.name ==~ /(package|sign)Release(Bundle)?/ }
    def missing = [${VARS.map((v) => `'${v}'`).join(', ')}].findAll { !System.getenv(it) }
    if (release && !missing.isEmpty()) {
        throw new GradleException("Выпускная сборка подписывается ключом Alveola, не отладочным: не заданы " + missing.join(', ') + ' (R2.7.4)')
    }
}
`;

/**
 * Текст app/build.gradle шаблона Expo → с подписью выпуска; повторный вызов ничего не меняет.
 * @param {string} contents
 * @returns {string}
 */
function applyReleaseSigning(contents) {
  if (contents.includes(MARK)) return contents;
  if (!DEBUG_END.test(contents) || !RELEASE_SIGNING.test(contents)) {
    throw new Error('withReleaseSigning: в app/build.gradle не найдены signingConfigs.debug и buildTypes.release шаблона Expo');
  }
  return (
    contents
      .replace(DEBUG_END, (_, /** @type {string} */ block, /** @type {string} */ indent) => block + RELEASE_CONFIG(indent))
      .replace(RELEASE_SIGNING, `$1$2// ${MARK}\n$2signingConfig signingConfigs.release`) + GUARD
  );
}

/** @type {import('expo/config-plugins').ConfigPlugin} */
function withReleaseSigning(config) {
  return withAppBuildGradle(config, (c) => {
    c.modResults.contents = applyReleaseSigning(c.modResults.contents);
    return c;
  });
}

module.exports = withReleaseSigning;
module.exports.applyReleaseSigning = applyReleaseSigning;
module.exports.SIGNING_VARS = VARS;
