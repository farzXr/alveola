# deploy

Описания развёртывания. Каталоги появляются в задачах, которые их
наполняют (`00-conventions.md`, раздел 2):

| Каталог | Содержание | Задача |
|---|---|---|
| `compose/` | `docker-compose.yml` локального окружения `dev` | R0.1.4 |
| `postgres/` | `bootstrap.sql`: пользователи входа `alveola_owner` и `alveola` | R0.1.4 |
| `keycloak/` | Экспорт областей (realm) для импорта при старте | R0.1.4 (каталог), R0.4.1 (области) |
| `emqx/` | Конфигурация брокера MQTT | R0.3.3 |
| `helm/alveola/` | Helm-чарт монолита (R0–R1): Deployment, задача миграций, PDB, NetworkPolicy; значения `values-staging.yaml` | R0.3.9 |
| `staging/` | Хранилища, брокер и SMTP-заглушка `staging` (CloudNativePG, Altinity, EMQX, Redis, Mailpit) и `install.sh` администратора; резервное копирование (Barman Cloud Plugin, clickhouse-backup, уборка версий бакета) и `restore.sh` — копии и восстановление | R0.3.9, R0.10.4 |
