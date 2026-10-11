{{- /*
  Профиль заводского сертификата устройства (R1.1.1; 08-threat-model…,
  T-11d, M-13): индивидуален для каждого устройства, выпускается станцией
  производства заводским промежуточным центром по запросу на сертификат,
  сформированному устройством (ключ — в периферии DS ESP32-S3 и устройство
  не покидает).

  Данные шаблона (step certificate sign --set; в шаблоне —
  .Insecure.User): deviceID — идентификатор
  устройства из файла партии (alveola device import), serialNumber —
  серийный номер. Общее имя запроса обязано совпадать с deviceID, ключ —
  RSA не короче 3072 бит либо ECDSA P-256/P-384: иначе выпуск отвергается.
  Тот же профиль у domain.SignFactoryCertificate (стенды и тесты).
*/ -}}
{{- $key := .Insecure.CR.PublicKey }}
{{- $device := .Insecure.User.deviceID }}
{{- $serial := .Insecure.User.serialNumber }}
{{- if typeIs "*rsa.PublicKey" $key }}
  {{- if lt $key.Size 384 }}{{ fail "ключ RSA короче 3072 бит" }}{{ end }}
{{- else if typeIs "*ecdsa.PublicKey" $key }}
  {{- if not (has $key.Curve.Params.Name (list "P-256" "P-384")) }}{{ fail "кривая ECDSA не P-256 и не P-384" }}{{ end }}
{{- else }}
  {{- fail "тип ключа не RSA и не ECDSA" }}
{{- end }}
{{- if not $device }}{{ fail "не задан deviceID" }}{{ end }}
{{- if not $serial }}{{ fail "не задан serialNumber" }}{{ end }}
{{- if ne .Insecure.CR.Subject.CommonName $device }}{{ fail "общее имя запроса не совпадает с deviceID" }}{{ end }}
{
  "subject": {"commonName": {{ toJson $device }}, "serialNumber": {{ toJson $serial }}},
{{- if typeIs "*rsa.PublicKey" $key }}
  "keyUsage": ["keyEncipherment", "digitalSignature"],
{{- else }}
  "keyUsage": ["digitalSignature"],
{{- end }}
  "extKeyUsage": ["clientAuth"]
}
