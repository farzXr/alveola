// Постраничные перечни контракта: { items, nextCursor }, следующая
// страница — по nextCursor (параметры Cursor и Limit, предел limit — 200).
//
// Перечни, которые экран показывает целиком и по которым ищет (участники
// для имён адресатов журнала, приглашения, свои каналы), читаются всеми
// страницами сразу; длинные журналы — по странице на «Показать ещё»
// (useInfiniteQuery, nextPageParam).

/** Страница перечня в ответе контракта. */
export interface Page<T> {
  items: T[];
  nextCursor?: string | null;
}

/** Наибольший размер страницы (контракт, параметр limit). */
export const MAX_PAGE = 200;

/**
 * Все элементы перечня: fetchPage запрашивает страницу по курсору
 * (undefined — первая). Курсор, не продвинувший перечень, — конец:
 * дефект сервера не зацикливает вкладку.
 */
export async function collectPages<T>(fetchPage: (cursor: string | undefined) => Promise<Page<T>>): Promise<T[]> {
  const items: T[] = [];
  let cursor: string | undefined;
  for (;;) {
    const page = await fetchPage(cursor);
    items.push(...page.items);
    const next = page.nextCursor ?? undefined;
    if (next === undefined || next === cursor) return items;
    cursor = next;
  }
}

/**
 * getNextPageParam для useInfiniteQuery: курсор следующей страницы либо
 * undefined — страниц больше нет (в том числе курсор не продвинулся).
 */
export function nextPageParam<T>(last: Page<T>, _pages: unknown, current: string | undefined): string | undefined {
  const next = last.nextCursor ?? undefined;
  return next === current ? undefined : next;
}
