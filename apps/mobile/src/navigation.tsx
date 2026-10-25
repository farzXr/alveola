// Навигация приложения: три вкладки (показания, тревоги, профиль) и стек
// карточек поверх вкладки (устройство, тревога). Собственная, а не React
// Navigation: экранов пять, переходы — только «открыть карточку» и
// «назад»; библиотека навигации принесла бы ещё два нативных модуля
// (react-native-screens, gesture-handler), которые обновляются вместе с
// Expo SDK, и ничего, чем приложение пользуется. Аппаратная кнопка
// «Назад» Android закрывает карточку, на вкладке — уходит на первую
// вкладку, на первой — сворачивает приложение (поведение системы).
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { BackHandler } from 'react-native';

export type Tab = 'dashboard' | 'alerts' | 'profile';

export type Route = { name: 'device'; deviceId: string; title: string } | { name: 'alert'; alertId: string };

export interface Navigation {
  tab: Tab;
  /** Верхняя карточка стека; undefined — показана вкладка. */
  route: Route | undefined;
  selectTab(tab: Tab): void;
  open(route: Route): void;
  back(): boolean;
}

const NavigationContext = createContext<Navigation | undefined>(undefined);

export function NavigationProvider({ children, initialTab = 'dashboard' }: { children: ReactNode; initialTab?: Tab }) {
  const [tab, setTab] = useState<Tab>(initialTab);
  const [stack, setStack] = useState<Route[]>([]);

  const selectTab = useCallback((next: Tab) => {
    setTab(next);
    setStack([]);
  }, []);
  const open = useCallback((route: Route) => {
    setStack((s) => [...s, route]);
  }, []);
  const back = useCallback((): boolean => {
    if (stack.length > 0) {
      setStack((s) => s.slice(0, -1));
      return true;
    }
    if (tab !== 'dashboard') {
      setTab('dashboard');
      return true;
    }
    return false;
  }, [stack.length, tab]);

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', back);
    return () => {
      sub.remove();
    };
  }, [back]);

  const value = useMemo<Navigation>(
    () => ({ tab, route: stack.at(-1), selectTab, open, back }),
    [tab, stack, selectTab, open, back],
  );
  return <NavigationContext.Provider value={value}>{children}</NavigationContext.Provider>;
}

export function useNavigation(): Navigation {
  const n = useContext(NavigationContext);
  if (n === undefined) throw new Error('useNavigation вне NavigationProvider');
  return n;
}
