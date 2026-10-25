// Модули Node.js, которые читают тесты (jest работает в Node.js): только
// нужные функции. @types/node целиком не подключается — его глобальные
// объявления (Buffer, process.*) сделали бы допустимым в коде приложения
// то, чего в React Native нет.
declare module 'node:fs' {
  export function readFileSync(path: string): Uint8Array;
}

declare module 'node:zlib' {
  export function inflateSync(data: Uint8Array): Uint8Array;
}
