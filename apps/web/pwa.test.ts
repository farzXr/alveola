// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { precacheList, precacheVersion } from './pwa.ts';

describe('precacheList', () => {
  it('все файлы сборки, кроме воркера и карт исходников; пути от корня', () => {
    expect(
      precacheList([
        'index.html',
        'sw.js',
        'manifest.webmanifest',
        'assets/index-abc.js',
        'assets/index-abc.js.map',
        'assets/DevicePage-def.js',
        'assets/uplot-123.js',
        'icons/icon-192.png',
        '.vite/manifest.json',
      ]),
    ).toEqual([
      '/assets/DevicePage-def.js',
      '/assets/index-abc.js',
      '/assets/uplot-123.js',
      '/icons/icon-192.png',
      '/index.html',
      '/manifest.webmanifest',
    ]);
  });
});

describe('precacheVersion', () => {
  it('меняется со списком файлов и с содержимым файлов без хеша; от порядка не зависит', () => {
    const base = [
      { path: '/assets/index-abc.js' },
      { path: '/index.html', content: '<html>1</html>' },
    ];
    const v = precacheVersion(base);
    expect(v).toMatch(/^[0-9a-f]{12}$/);
    expect(precacheVersion([...base].reverse())).toBe(v);
    expect(precacheVersion([{ path: '/assets/index-xyz.js' }, base[1]!])).not.toBe(v);
    expect(precacheVersion([base[0]!, { path: '/index.html', content: '<html>2</html>' }])).not.toBe(v);
  });
});
