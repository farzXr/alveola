import { describe, expect, it, vi } from 'vitest';
import { collectPages, nextPageParam } from './pagination.ts';

describe('collectPages', () => {
  it('собирает страницы по nextCursor до конца', async () => {
    const fetchPage = vi.fn((cursor: string | undefined) =>
      Promise.resolve(cursor === undefined ? { items: [1, 2], nextCursor: 'c2' } : { items: [3], nextCursor: null }),
    );
    expect(await collectPages(fetchPage)).toEqual([1, 2, 3]);
    expect(fetchPage.mock.calls.map(([c]) => c)).toEqual([undefined, 'c2']);
  });

  it('курсор, не продвинувший перечень, — конец (дефект сервера не зацикливает)', async () => {
    const fetchPage = vi.fn((cursor: string | undefined) =>
      Promise.resolve({ items: [cursor ?? 'first'], nextCursor: 'same' }),
    );
    expect(await collectPages(fetchPage)).toEqual(['first', 'same']);
    expect(fetchPage).toHaveBeenCalledTimes(2);
  });
});

describe('nextPageParam', () => {
  it('следующий курсор либо undefined', () => {
    expect(nextPageParam({ items: [], nextCursor: 'c2' }, [], undefined)).toBe('c2');
    expect(nextPageParam({ items: [], nextCursor: null }, [], 'c1')).toBeUndefined();
    expect(nextPageParam({ items: [], nextCursor: 'c1' }, [], 'c1')).toBeUndefined();
  });
});
