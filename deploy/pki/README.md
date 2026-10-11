# deploy/pki

Процедура PKI устройств (R1.1.1; `13a-technology-stack.md`, раздел 11.1;
`08-threat-model…`, T-56, M-55; риск R-15). Сценарий `pki.sh` выпускает
весь материал step CLI (установленным либо в контейнере
`smallstep/step-cli:0.31.0`); `factory.tpl` — профиль заводского
сертификата.

```
Корень устройств (офлайн, P-384, 10 лет)
└── промежуточный центр устройств (step-ca, P-256, 1 год) ── операционные сертификаты (≤ 90 сут, CN = device_id)
Корень серверов (офлайн, P-384, 20 лет) — якорь доверия прошивки
└── центр серверов (cert-manager, P-256, 1 год) ── device.<домен>, mqtt.<домен>
Заводской корень (офлайн, P-384, 20 лет)
└── заводской промежуточный центр (станция производства, P-256, 11 лет) ── заводские сертификаты (10 лет)
```

**Три корня**: брокер принимает любой сертификат с цепочкой до корня
устройств, а EMQX 5.8 не умеет ни частичной цепочки, ни проверки
назначения ключа клиента — и заводской, и серверный сертификат под общим
корнем принимались бы им как операционные (проверено на 5.8.6). Под
корнем устройств — только центр step-ca; прошивка доверяет корню серверов.

| Шаг | Где | Команда | Результат |
|---|---|---|---|
| 1 | Офлайн-машина | `PKI_PASSWORD_FILE=root.pw pki.sh device-root DIR` | `device-root.crt`, `device-root.key` |
| 2 | Офлайн-машина | `PKI_CA_PASSWORD_FILE=root.pw PKI_PASSWORD_FILE=DIR/device-issuing.password pki.sh device-issuing DIR` | промежуточный центр устройств |
| 3 | Офлайн-машина | `PKI_PASSWORD_FILE=sroot.pw pki.sh server-root DIR`, затем `PKI_CA_PASSWORD_FILE=sroot.pw pki.sh server-ca DIR` | корень серверов (его сертификат — в прошивку) и центр серверов (ключ без пароля: его читает Issuer cert-manager, R1.1.2) |
| 4 | Офлайн-машина | `PKI_PASSWORD_FILE=froot.pw pki.sh factory-root DIR`, затем `PKI_CA_PASSWORD_FILE=froot.pw PKI_PASSWORD_FILE=fiss.pw pki.sh factory-issuing DIR` | заводская иерархия |
| 5 | Офлайн-машина | `pki.sh provisioner DIR`, `pki.sh bundle DIR`, `pki.sh check DIR` | ключ JWK провизионера, `device-ca.pem`, `factory-ca.pem` |
| 6 | Машина администратора | копия DIR **без** `*-root.key` → `PKI_DIR=… deploy/staging/install.sh` | step-ca и ConfigMap `device-pki` в кластере; `server-root.crt` — в сборку прошивки (R1.1.7) |
| 7 | Станция производства | `PKI_CA_PASSWORD_FILE=fiss.pw pki.sh factory-cert DIR запрос.csr <device_id> <серийный номер> устройство.crt` (ключ в аппаратном модуле — `PKI_KMS=pkcs11:…`) | заводской сертификат |

Хранение и восстановление материала, учебное восстановление раз в
полгода — `13-runbook.md`, плейбук 4.43; смена промежуточного центра —
плейбук 4.29.

`pki.sh dev DIR` — весь набор без паролей и сертификат сервера
`localhost` для `deploy/compose` (`make dev-pki`, каталог
`deploy/compose/pki`, вне git). Проверка процедуры —
`go test -tags=integration ./deploy/pki/`.
