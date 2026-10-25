// Общая подготовка тестов: сброс подмен между тестами.
afterEach(() => {
  jest.restoreAllMocks();
});
