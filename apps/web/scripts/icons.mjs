// Иконки PWA (R0.9.7): node scripts/icons.mjs (pnpm --filter @alveola/web
// run icons) пишет PNG в public/icons. Файлы закоммичены; скрипт нужен,
// только чтобы перерисовать их (другой цвет, размер), и не требует
// зависимостей: картинка считается попиксельно, PNG кодируется zlib из
// Node.
//
// Рисунок — три альвеолы (круги) на фоне основного цвета интерфейса
// (blue.7 палитры Mantine). Иконки:
//   icon-192.png, icon-512.png   — purpose any: скруглённый квадрат на
//                                   прозрачном поле;
//   icon-maskable-512.png        — purpose maskable: фон во весь квадрат,
//                                   рисунок в безопасной зоне (круг 80 %);
//   apple-touch-icon.png (180)   — iOS: без прозрачности (iOS заливает её
//                                   чёрным);
//   badge-72.png                 — значок строки состояния Android:
//                                   только белый рисунок на прозрачном.
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const OUT = join(dirname(fileURLToPath(import.meta.url)), '..', 'public', 'icons');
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
 * Рисунок size×size: background — 'rounded' | 'full' | 'none'; scale —
 * доля стороны под рисунок (безопасная зона maskable — 0,8).
 */
function draw(size, background, scale) {
  const rgba = Buffer.alloc(size * size * 4);
  const offset = (size * (1 - scale)) / 2;
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const px = x + 0.5;
      const py = y + 0.5;
      let bg = 0;
      if (background === 'full') bg = 1;
      if (background === 'rounded') bg = roundedSquare(px, py, size, 0.22);
      let fg = 0;
      for (const c of CIRCLES) {
        fg = Math.max(fg, coverage(px, py, offset + c.x * size * scale, offset + c.y * size * scale, c.r * size * scale));
      }
      // Белый рисунок поверх фона: смешение по покрытию.
      const alpha = background === 'none' ? fg : Math.max(bg, fg);
      const color = BLUE.map((b, i) => Math.round(b * (1 - fg) + WHITE[i] * fg));
      const i = (y * size + x) * 4;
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

function png(size, rgba) {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(size, 0);
  ihdr.writeUInt32BE(size, 4);
  ihdr[8] = 8; // бит на канал
  ihdr[9] = 6; // RGBA
  // Каждая строка — байт фильтра (0, без фильтра) и пиксели.
  const raw = Buffer.alloc(size * (size * 4 + 1));
  for (let y = 0; y < size; y++) {
    raw[y * (size * 4 + 1)] = 0;
    rgba.copy(raw, y * (size * 4 + 1) + 1, y * size * 4, (y + 1) * size * 4);
  }
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', deflateSync(raw, { level: 9 })),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

const ICONS = [
  { name: 'icon-192.png', size: 192, background: 'rounded', scale: 1 },
  { name: 'icon-512.png', size: 512, background: 'rounded', scale: 1 },
  { name: 'icon-maskable-512.png', size: 512, background: 'full', scale: 0.8 },
  { name: 'apple-touch-icon.png', size: 180, background: 'full', scale: 0.9 },
  { name: 'badge-72.png', size: 72, background: 'none', scale: 1 },
];

mkdirSync(OUT, { recursive: true });
for (const icon of ICONS) {
  writeFileSync(join(OUT, icon.name), png(icon.size, draw(icon.size, icon.background, icon.scale)));
  console.log(`public/icons/${icon.name} ${icon.size}×${icon.size}`);
}
