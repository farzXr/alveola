package ru.alveola.push

import ru.rustore.sdk.pushclient.messaging.model.RemoteMessage
import ru.rustore.sdk.pushclient.messaging.service.RuStoreMessagingService

/**
 * Служба сообщений RuStore Push: новый токен и данные сообщений — модулю
 * AlveolaPush. Уведомление (title, body) показывает сам SDK в канале
 * Android из сообщения (alerts).
 */
class AlveolaRuStoreMessagingService : RuStoreMessagingService() {
  override fun onNewToken(token: String) {
    PushEvents.token(token)
  }

  override fun onMessageReceived(message: RemoteMessage) {
    PushEvents.message(message.data)
  }
}
