package ru.alveola.push

import android.content.Intent
import expo.modules.kotlin.Promise
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition

/**
 * Модуль Expo «AlveolaPush» (R2.7.3): RuStore Push для JS
 * (src/push/rustore.ts). Реализация RuStore — RuStoreBridge из
 * src/rustore (SDK подключён) либо src/stub (сборка без проекта RuStore).
 *
 * События: onRuStoreToken (новый токен — onNewToken службы),
 * onRuStoreMessage (данные сообщения — код подтверждения канала),
 * onRuStoreOpened (данные уведомления, по которому открыто приложение).
 */
class AlveolaPushModule : Module() {
  override fun definition() = ModuleDefinition {
    Name("AlveolaPush")

    Events(TOKEN_EVENT, MESSAGE_EVENT, OPENED_EVENT)

    OnCreate {
      PushEvents.listener = object : PushEvents.Listener {
        override fun onToken(token: String) {
          sendEvent(TOKEN_EVENT, mapOf("token" to token))
        }

        override fun onMessage(data: Map<String, String>) {
          sendEvent(MESSAGE_EVENT, mapOf("data" to data))
        }
      }
    }

    OnDestroy {
      PushEvents.listener = null
    }

    /** Подключён ли RuStore Push в этой сборке и доступен ли на устройстве. */
    AsyncFunction("ruStoreAvailable") { promise: Promise ->
      RuStoreBridge.available({ promise.resolve(it) }, { promise.resolve(false) })
    }

    /** Токен RuStore Push; отказ — сообщение SDK. */
    AsyncFunction("ruStoreToken") { promise: Promise ->
      RuStoreBridge.token({ promise.resolve(it) }, { promise.reject("ERR_RUSTORE_TOKEN", it, null) })
    }

    /**
     * Данные уведомления, по которому запущено приложение (дополнения
     * намерения запуска: type, alertId), однократно; null — запуск не по
     * уведомлению.
     */
    Function("takeLaunchData") {
      val intent = appContext.currentActivity?.intent ?: return@Function null
      val data = alertData(intent) ?: return@Function null
      intent.removeExtra("type")
      data
    }

    OnNewIntent { intent ->
      alertData(intent)?.let { sendEvent(OPENED_EVENT, mapOf("data" to it)) }
    }
  }

  /** Данные тревоги из дополнений намерения: строки type = alert и alertId. */
  private fun alertData(intent: Intent): Map<String, String>? {
    val extras = intent.extras ?: return null
    if (extras.getString("type") != "alert") return null
    val alertId = extras.getString("alertId") ?: return null
    return mapOf("type" to "alert", "alertId" to alertId, "repeatIndex" to (extras.getString("repeatIndex") ?: "0"))
  }

  companion object {
    const val TOKEN_EVENT = "onRuStoreToken"
    const val MESSAGE_EVENT = "onRuStoreMessage"
    const val OPENED_EVENT = "onRuStoreOpened"
  }
}
