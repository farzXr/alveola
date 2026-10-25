package ru.alveola.push

/**
 * Заглушка: сборка без RuStore Push (свойство Gradle alveola.rustore не
 * задано). Провайдер недоступен — приложение регистрирует токен FCM.
 */
object RuStoreBridge {
  fun available(ok: (Boolean) -> Unit, @Suppress("UNUSED_PARAMETER") fail: (String) -> Unit) {
    ok(false)
  }

  fun token(@Suppress("UNUSED_PARAMETER") ok: (String) -> Unit, fail: (String) -> Unit) {
    fail("RuStore Push не подключён к этой сборке")
  }
}
