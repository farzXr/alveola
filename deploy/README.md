# deploy

Описания развёртывания. Каталоги появляются в задачах, которые их
наполняют (`00-conventions.md`, раздел 2):

| Каталог | Содержание | Задача |
|---|---|---|
| `compose/` | `docker-compose.yml` локального окружения `dev` | R0.1.4 |
| `postgres/` | `bootstrap.sql`: пользователи входа `alveola_owner` и `alveola` | R0.1.4 |
| `keycloak/` | Экспорт областей (realm) для импорта при старте | R0.1.4 (каталог), R0.4.1 (области) |
| `emqx/` | Конфигурация брокера MQTT | R0.3.3 |
| `helm/alveola/` | Helm-чарт монолита (R0–R1): Deployment (постепенный выкат либо слоты синего-зелёного развёртывания), задача миграций, PDB, NetworkPolicy, Ingress; значения `values-staging.yaml`, `values-prod.yaml` | R0.3.9, R0.10.5 |
| `staging/` | Хранилища, брокер и SMTP-заглушка `staging` (CloudNativePG, Altinity, EMQX, Redis, Mailpit) и `install.sh` администратора; резервное копирование (Barman Cloud Plugin, clickhouse-backup, уборка версий бакета) и `restore.sh` — копии и восстановление; удостоверяющий центр устройств step-ca; движок авторизации Permify | R0.3.9, R0.10.4, R1.1.1, R1.3.1 |
| `prod/` | Пилотный prod: те же манифесты, что `staging/`, с отличиями prod (реплика PostgreSQL, без Mailpit, почтовый релей, имена `alveola.ru`) и `install.sh` администратора; вход (Traefik, сертификаты cert-manager) — общий со `staging/` | R0.10.5 |
| `pki/` | Процедура PKI устройств: корни, промежуточные центры, ключ провизионера step-ca, заводские сертификаты (`pki.sh`, step CLI) | R1.1.1 |
| `step-ca/` | Конфигурация удостоверяющего центра устройств step-ca: шаблон `ca.json`, профиль сертификата устройства | R1.1.1 |
| `policy/` | Политика допуска Kyverno: подпись образов платформы и перечня состава (`verify-images.yaml`), что может выкатить конвейер (`ci-deployer.yaml`), порождение (`render.py`), значения чарта Kyverno, тесты `kyverno test` | R1.8.1 |
| `ci/` | Права конвейера в кластере по OIDC-токену задания GitHub Actions (`ci-deployer.sh`, администратор) | R1.8.1 |
| `observability/` | Стек наблюдаемости пространства имён `observability`: OTel Collector, Tempo, Loki, Prometheus с Alertmanager, Grafana — значения чартов, сетевые политики, `install.sh` администратора | R2.6.1 |
