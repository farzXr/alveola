{{- /*
  Профиль операционного сертификата устройства (R1.1.1; FR-13, FR-17c):
  общее имя — device_id (subject одноразового токена провизионера; центр
  сверяет с ним общее имя запроса), альтернативных имён нет (брокер берёт
  идентичность из CN: mqtt.peer_cert_as_clientid = cn), назначение —
  только аутентификация клиента. Срок — claims провизионера в ca.json
  (не больше 2160 ч).

  Ключ — RSA не короче 3072 бит (операционный ключ устройства RSA-3072
  порождается на устройстве при каждом выпуске, R1.0.3) либо
  ECDSA P-256/P-384; иной центр отвергает: приложение проверяет запрос
  раньше (domain.ParseCSR), шаблон — вторая линия.

  Точка распределения списка отзыва (R1.1.5; FR-17b) — адрес, по которому
  брокер забирает список при проверке подключения: служебный слушатель
  приложения (http://alveola:9090/pki/device.crl в кластере). Задаётся
  templateData провизионера (crlURL в ca.json, подстановка @CRL_URL@); без
  него брокер (enable_crl_check) отклонил бы сертификат, поэтому выпуск
  без адреса — отказ.
*/ -}}
{{- if not .crlURL }}{{ fail "не задан адрес списка отзыва (templateData.crlURL)" }}{{ end }}
{{- $key := .Insecure.CR.PublicKey }}
{{- if typeIs "*rsa.PublicKey" $key }}
  {{- if lt $key.Size 384 }}{{ fail "ключ RSA короче 3072 бит" }}{{ end }}
{{- else if typeIs "*ecdsa.PublicKey" $key }}
  {{- if not (has $key.Curve.Params.Name (list "P-256" "P-384")) }}{{ fail "кривая ECDSA не P-256 и не P-384" }}{{ end }}
{{- else }}
  {{- fail "тип ключа не RSA и не ECDSA" }}
{{- end }}
{
  "subject": {"commonName": {{ toJson .Subject.CommonName }}},
{{- if typeIs "*rsa.PublicKey" $key }}
  "keyUsage": ["keyEncipherment", "digitalSignature"],
{{- else }}
  "keyUsage": ["digitalSignature"],
{{- end }}
  "extKeyUsage": ["clientAuth"],
  "crlDistributionPoints": [{{ toJson .crlURL }}]
}
