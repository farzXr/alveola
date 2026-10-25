// Иконки приложения Android (R2.7.2): node scripts/icons.mjs (pnpm
// --filter @alveola/mobile run icons) пишет PNG в assets. Рисунок и
// кодировщик PNG — те же, что у иконок PWA (apps/web/scripts/icons.mjs,
// R0.9.7): три белые альвеолы на основном цвете интерфейса; файлы
// закоммичены, скрипт нужен только для перерисовки и не требует
// зависимостей.
//
// Файлы (имена — из app.config.ts):
//   icon.png 1024                    — значок для Android до 8.0 и
//                                       исходник Expo: фон во весь квадрат;
//   android-icon-foreground.png 1024 — передний слой адаптивного значка:
//                                       белый рисунок на прозрачном в
//                                       безопасной зоне (66 из 108 dp —
//                                       доля 0,6); фон слоя — цвет
//                                       backgroundColor из app.config.ts;
//   android-icon-monochrome.png 1024 — тематический значок Android 13+:
//                                       тот же силуэт, цвет задаёт система.
//
// Графика карточек магазинов (R2.7.4) — в store/:
//   icon-512.png 512                 — значок карточки RuStore и Google
//                                       Play: 512×512, фон во весь квадрат
//                                       (RuStore не принимает прозрачных
//                                       краёв), до 1 МБ;
//   feature-graphic.png 1024×500     — обложка карточки Google Play.
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..');
const BLUE = [0x1c, 0x7e, 0xd6];
const WHITE = [0xff, 0xff, 0xff];

// Альвеолы: центр и радиус в долях стороны рисунка.
const CIRCLES = [
  { x: 0.38, y: 0.4, r: 0.2 },
  { x: 0.63, y: 0.43, r: 0.17 },
  { x: 0.48, y: 0.66, r: 0.16 },
];

/** Покрытие пикселя кругом со сглаживанием края в 1 пиксель. */
function coverage(px, py, cx, cy, r) {
  const d = Math.hypot(px - cx, py - cy) - r;
  return Math.max(0, Math.min(1, 0.5 - d));
}

/** Покрытие скруглённым квадратом (радиус угла — доля стороны). */
function roundedSquare(px, py, size, radius) {
  const r = radius * size;
  const qx = Math.max(Math.abs(px - size / 2) - (size / 2 - r), 0);
  const qy = Math.max(Math.abs(py - size / 2) - (size / 2 - r), 0);
  return Math.max(0, Math.min(1, 0.5 - (Math.hypot(qx, qy) - r)));
}

/**
 * Рисунок width×height: background — 'rounded' | 'full' | 'none'; scale —
 * доля меньшей стороны под рисунок (безопасная зона maskable — 0,8);
 * рисунок — по центру.
 */
function draw(width, height, background, scale) {
  const rgba = Buffer.alloc(width * height * 4);
  const size = Math.min(width, height);
  const offsetX = (width - size * scale) / 2;
  const offsetY = (height - size * scale) / 2;
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      const px = x + 0.5;
      const py = y + 0.5;
      let bg = 0;
      if (background === 'full') bg = 1;
      if (background === 'rounded') bg = roundedSquare(px, py, size, 0.22);
      let fg = 0;
      for (const c of CIRCLES) {
        fg = Math.max(fg, coverage(px, py, offsetX + c.x * size * scale, offsetY + c.y * size * scale, c.r * size * scale));
      }
      // Белый рисунок поверх фона: смешение по покрытию.
      const alpha = background === 'none' ? fg : Math.max(bg, fg);
      const color = BLUE.map((b, i) => Math.round(b * (1 - fg) + WHITE[i] * fg));
      const i = (y * width + x) * 4;
      rgba[i] = background === 'none' ? 255 : color[0];
      rgba[i + 1] = background === 'none' ? 255 : color[1];
      rgba[i + 2] = background === 'none' ? 255 : color[2];
      rgba[i + 3] = Math.round(alpha * 255);
    }
  }
  return rgba;
}

// --- PNG (RFC 2083): подпись, IHDR, IDAT (zlib), IEND --------------------

const CRC_TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});

function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function chunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length);
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body));
  return Buffer.concat([len, body, crc]);
}

function png(width, height, rgba) {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // бит на канал
  ihdr[9] = 6; // RGBA
  // Каждая строка — байт фильтра (0, без фильтра) и пиксели.
  const row = width * 4 + 1;
  const raw = Buffer.alloc(height * row);
  for (let y = 0; y < height; y++) {
    raw[y * row] = 0;
    rgba.copy(raw, y * row + 1, y * width * 4, (y + 1) * width * 4);
  }
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', deflateSync(raw, { level: 9 })),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

const ICONS = [
  { name: 'assets/icon.png', width: 1024, height: 1024, background: 'full', scale: 0.8 },
  { name: 'assets/android-icon-foreground.png', width: 1024, height: 1024, background: 'none', scale: 0.6 },
  { name: 'assets/android-icon-monochrome.png', width: 1024, height: 1024, background: 'none', scale: 0.6 },
  { name: 'store/icon-512.png', width: 512, height: 512, background: 'full', scale: 0.8 },
  { name: 'store/feature-graphic.png', width: 1024, height: 500, background: 'full', scale: 0.8 },
];

for (const icon of ICONS) {
  const file = join(ROOT, icon.name);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, png(icon.width, icon.height, draw(icon.width, icon.height, icon.background, icon.scale)));
  console.log(`${icon.name} ${icon.width}×${icon.height}`);
}
