# deploy/step-ca

Конфигурация удостоверяющего центра устройств step-ca 0.30.2 (R1.1.1;
`13a-technology-stack.md`, раздел 11.1). Одни и те же файлы — у
`staging`/`prod` (`deploy/staging/step-ca.yaml`, заполняет
`deploy/staging/install.sh`), `deploy/compose` (`pki.sh dev` пишет
`deploy/compose/pki/step-ca.json`) и тестов (`testkit.StepCA`).

| Файл | Назначение |
|---|---|
| `ca.json` | Шаблон конфигурации: промежуточный центр устройств, провизионер JWK `alveola-provisioning` с шаблоном `device.tpl`, сроки сертификатов (по умолчанию и не больше 2160 ч — FR-17c), продление средствами центра выключено (`disableRenewal`: ротация — только через платформу, R1.1.6), список отзыва (`crl`). Подстановки: `"@DNS_NAMES@"` — имена центра (по ним проверяется аудитория токена), `"@DB@"` — база (`staging`: PostgreSQL `stepca`; dev и тесты — badger), `"@PROVISIONER_KEY@"` — открытый ключ провизионера |
| `device.tpl` | Профиль операционного сертификата: CN = `device_id`, без альтернативных имён, `clientAuth`; ключ RSA ≥ 3072 бит либо ECDSA P-256/P-384, иначе отказ |

Почему провизионер JWK, а не X5C, — `internal/device/provisioning/adapter/stepca`.
