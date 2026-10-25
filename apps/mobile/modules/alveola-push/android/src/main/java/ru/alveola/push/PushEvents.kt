package ru.alveola.push

/**
 * Связь службы сообщений RuStore (её создаёт система, а не JS) с модулем
 * AlveolaPush: модуль подписывается при создании, события до подписки
 * (сообщение пришло, пока JS ещё не загружен) теряются — код
 * подтверждения приложение запрашивает повторно, а новый токен читает
 * при запуске (ruStoreToken).
 */
object PushEvents {
  @Volatile
  var listener: Listener? = null

  interface Listener {
    fun onToken(token: String)
    fun onMessage(data: Map<String, String>)
  }

  fun token(token: String) {
    listener?.onToken(token)
  }

  fun message(data: Map<String, String>) {
    listener?.onMessage(data)
  }
}
