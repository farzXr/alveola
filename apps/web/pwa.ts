// Сборка сервис-воркера (R0.9.7): плагин Vite, который после сборки
// приложения собирает src/sw/sw.ts в dist/sw.js и подставляет в него
// список предзагрузки — все файлы этой сборки — и версию.
//
// Решение реализации: свой плагин, а не vite-plugin-pwa. Тот строит
// воркер через workbox-build — это собственные rollup, babel и terser и
// около двухсот транзитивных пакетов ради того, что здесь занимает
// несколько десятков строк: список файлов сборки и версия кэша. Логику
// воркера (push, сообщения странице, щелчок по оповещению, запрет кэша
// API) всё равно пришлось бы писать самим (режим injectManifest).
import { createHash } from 'node:crypto';
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative, resolve, sep } from 'node:path';
import { build, type Plugin, type ResolvedConfig } from 'vite';

/** Файл воркера в корне сборки: его область действия — весь источник. */
export const SW_FILE = 'sw.js';

/**
 * Пути предзагрузки из имён файлов сборки (относительно dist): всё, кроме
 * самого воркера и карт исходников. Путь — от корня источника, как его
 * запрашивает браузер.
 */
export function precacheList(files: readonly string[]): string[] {
  return files
    .map((file) => file.split(sep).join('/'))
    .filter((file) => file !== SW_FILE && !file.endsWith('.map') && !file.startsWith('.vite/'))
    .map((file) => `/${file}`)
    .sort();
}

/**
 * Версия кэша: хеш списка файлов и содержимого файлов без хеша в имени
 * (index.html, манифест, иконки). Файлы сборки несут хеш содержимого в
 * имени, и их смена меняет список.
 */
export function precacheVersion(entries: readonly { path: string; content?: Uint8Array | string }[]): string {
  const hash = createHash('sha256');
  for (const entry of [...entries].sort((a, b) => a.path.localeCompare(b.path))) {
    hash.update(entry.path);
    if (entry.content !== undefined) hash.update(entry.content);
  }
  return hash.digest('hex').slice(0, 12);
}

/** Файлы каталога рекурсивно, пути относительно него. */
function listFiles(dir: string): string[] {
  return readdirSync(dir, { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => relative(dir, join(entry.parentPath, entry.name)));
}

export function serviceWorker(): Plugin {
  let config: ResolvedConfig;
  return {
    name: 'alveola-service-worker',
    // Только сборка: в dev-сервере воркера нет (раздел 6 задачи R0.9.7).
    apply: 'build',
    configResolved(resolved) {
      config = resolved;
    },
    async closeBundle() {
      const outDir = resolve(config.root, config.build.outDir);
      const files = precacheList(listFiles(outDir));
      // Содержимое — у файлов без хеша в имени: всё, что вне assets/.
      const version = precacheVersion(
        files.map((path) => ({
          path,
          content: path.startsWith('/assets/') ? undefined : readFileSync(join(outDir, path.slice(1))),
        })),
      );
      await build({
        configFile: false,
        root: config.root,
        logLevel: 'warn',
        publicDir: false,
        define: {
          __ALVEOLA_PRECACHE__: JSON.stringify(files),
          __ALVEOLA_VERSION__: JSON.stringify(version),
        },
        build: {
          outDir,
          emptyOutDir: false,
          copyPublicDir: false,
          lib: {
            entry: resolve(config.root, 'src/sw/sw.ts'),
            formats: ['iife'],
            name: 'alveolaServiceWorker',
            fileName: () => SW_FILE,
          },
        },
      });
      config.logger.info(`${SW_FILE}: предзагрузка ${files.length} файлов, версия ${version}`);
    },
  };
}
