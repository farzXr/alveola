// Публикация в магазинах (R2.7.4): карточка store/listing.json в пределах
// полей RuStore Консоли и Play Console, адреса — те же, что в приложении;
// графика карточки — по требованиям обоих магазинов; плагин подписи
// выпуска переключает release с отладочного ключа на ключ Alveola.
import { readFileSync } from 'node:fs';
import { inflateSync } from 'node:zlib';
import { APPLICATION_ID } from '../app.config.ts';
import releaseSigning from '../plugins/withReleaseSigning.js';
import listing from '../store/listing.json';
import { PRIVACY_URL } from './screens/LoginScreen.tsx';

/** Путь от каталога приложения (apps/mobile): тест лежит в src/. */
function fromRoot(path: string): string {
  const testPath = expect.getState().testPath ?? '';
  return `${testPath.slice(0, testPath.lastIndexOf('/src/'))}/${path}`;
}

describe('карточка магазинов', () => {
  // RuStore: название до 30, краткое описание до 80, подробное до 4000
  // (https://www.rustore.ru/help/developers/publishing-and-verifying-apps/app-publication);
  // Google Play: те же 30/80/4000, «Что нового» до 500
  // (https://support.google.com/googleplay/android-developer/answer/9866151).
  it.each([
    ['title', 30, listing.title],
    ['shortDescription', 80, listing.shortDescription],
    ['fullDescription', 4000, listing.fullDescription],
    ['releaseNotes', 500, listing.releaseNotes],
  ])('%s — не длиннее %i знаков', (_, limit, text) => {
    expect(text.trim()).not.toBe('');
    // Длина в единицах UTF-16 — не меньше числа знаков: проверка строже консолей.
    expect(text.length).toBeLessThanOrEqual(limit);
  });

  it('пакет и политика ПДн — те же, что в приложении (R1.8.6)', () => {
    expect(listing.applicationId).toBe(APPLICATION_ID);
    expect(listing.privacyPolicyUrl).toBe(PRIVACY_URL);
    expect(listing.accountDeletionUrl).toMatch(/^https:\/\//);
  });

  it('в декларации данных — каждая категория, которую приложение передаёт серверу', () => {
    const types = listing.dataSafety.collected.map((d) => d.type);
    expect(types).toEqual(expect.arrayContaining(['Name', 'Email address', 'Device or other IDs']));
    // Токен push — только при включении push (R2.7.3): необязательный.
    expect(listing.dataSafety.collected.find((d) => d.type === 'Device or other IDs')?.optional).toBe(true);
    expect(listing.dataSafety.collected.every((d) => !d.shared)).toBe(true);
  });
});

/** Ширина, высота, непрозрачность и размер файла PNG (RGBA 8 бит, без чересстрочности). */
function pngInfo(file: string): { width: number; height: number; opaque: boolean; bytes: number } {
  const buf = readFileSync(fromRoot(file));
  const view = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
  const width = view.getUint32(16);
  const height = view.getUint32(20);
  expect([buf[24], buf[25]]).toEqual([8, 6]);
  const parts: Uint8Array[] = [];
  for (let off = 8; off < buf.length; ) {
    const len = view.getUint32(off);
    if (String.fromCharCode(...buf.subarray(off + 4, off + 8)) === 'IDAT') parts.push(buf.subarray(off + 8, off + 8 + len));
    off += 12 + len;
  }
  const idat = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  parts.reduce((at, p) => {
    idat.set(p, at);
    return at + p.length;
  }, 0);
  const raw = inflateSync(idat);
  let opaque = true;
  const row = width * 4 + 1;
  for (let y = 0; y < height && opaque; y++) {
    // scripts/icons.mjs пишет строки без фильтра (байт фильтра 0).
    expect(raw[y * row]).toBe(0);
    for (let x = 0; x < width; x++) {
      if (raw[y * row + 1 + x * 4 + 3] !== 255) {
        opaque = false;
        break;
      }
    }
  }
  return { width, height, opaque, bytes: buf.length };
}

describe('графика карточки', () => {
  it('значок 512×512 без прозрачности до 1 МБ (RuStore — фон во всю площадь, Google Play — до 1024 КБ)', () => {
    const info = pngInfo(listing.icon);
    expect([info.width, info.height, info.opaque]).toEqual([512, 512, true]);
    expect(info.bytes).toBeLessThanOrEqual(1024 * 1024);
  });

  it('обложка Google Play 1024×500', () => {
    const info = pngInfo(listing.googlePlay.featureGraphic);
    expect([info.width, info.height, info.opaque]).toEqual([1024, 500, true]);
  });
});

// Фрагмент app/build.gradle шаблона Expo (expo prebuild, SDK 58).
const TEMPLATE = `android {
    signingConfigs {
        debug {
            storeFile file('debug.keystore')
            storePassword 'android'
            keyAlias 'androiddebugkey'
            keyPassword 'android'
        }
    }
    buildTypes {
        debug {
            signingConfig signingConfigs.debug
        }
        release {
            // Caution! In production, you need to generate your own keystore file.
            // see https://reactnative.dev/docs/signed-apk-android.
            signingConfig signingConfigs.debug
            minifyEnabled enableMinifyInReleaseBuilds
        }
    }
}
`;

describe('подпись выпуска (plugins/withReleaseSigning.js)', () => {
  it('release — ключом из ALVEOLA_SIGNING_*, debug — прежним; без ключа выпуск останавливается', () => {
    const out = releaseSigning.applyReleaseSigning(TEMPLATE);
    const release = out.slice(out.indexOf('buildTypes'));
    expect(release).toContain('signingConfig signingConfigs.release');
    expect(release.match(/signingConfig signingConfigs\.debug/g)).toHaveLength(1);
    expect(out).not.toContain('Caution!');
    for (const v of releaseSigning.SIGNING_VARS) expect(out).toContain(`System.getenv('${v}')`);
    expect(out).toContain('throw new GradleException');
    // Повторный prebuild без --clean не дублирует блоки.
    expect(releaseSigning.applyReleaseSigning(out)).toBe(out);
  });

  it('другой шаблон — ошибка prebuild, а не тихая отладочная подпись', () => {
    expect(() => releaseSigning.applyReleaseSigning('android {}')).toThrow(/signingConfigs\.debug/);
  });
});
