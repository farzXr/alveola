package ru.alveola.push

import ru.rustore.sdk.core.feature.model.FeatureAvailabilityResult
import ru.rustore.sdk.pushclient.RuStorePushClient

/**
 * RuStore Push через SDK ru.rustore.sdk:pushclient. SDK инициализируется
 * автоматически по meta-data ru.rustore.sdk.pushclient.project_id
 * манифеста приложения (plugins/withRuStorePush.js).
 */
object RuStoreBridge {
  fun available(ok: (Boolean) -> Unit, fail: (String) -> Unit) {
    RuStorePushClient.checkPushAvailability()
      .addOnSuccessListener { ok(it is FeatureAvailabilityResult.Available) }
      .addOnFailureListener { fail(it.message ?: it.toString()) }
  }

  fun token(ok: (String) -> Unit, fail: (String) -> Unit) {
    RuStorePushClient.getToken()
      .addOnSuccessListener { ok(it) }
      .addOnFailureListener { fail(it.message ?: it.toString()) }
  }
}
