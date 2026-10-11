# Журнал изменений

Формируется автоматически из истории git командой `make changelog`
(git-cliff, конфигурация `cliff.toml`). Вручную не редактируется:
правка пропадёт при следующей генерации. Изменение попадает сюда через
сообщение коммита в формате conventional commits с идентификатором
задачи.

## Не выпущено

### Новое

- **platform:** config with koanf and validator, fail-fast, Secret type; clock [R0.2.1]
- **platform:** otel tracing, prometheus metrics, slog bridge; httpx middleware chain; apperr kinds [R0.2.2]
- **repo:** entrypoint with serve subcommand, wire injector, errgroup and graceful shutdown [R0.2.3]
- **platform:** pg pool with tenant and system transactions, roles and platform schema migrations, migrate subcommand [R0.2.4]
- **admin:** immutable audit log with insert-only writer role, triggers, RLS and append API [R0.2.7]
- **platform:** transactional outbox writer, leased publisher and reconciler over per-schema outbox tables [R0.2.8]
- **platform:** msgbus port and in-process bus over outbox and river with per-key ordering and event_id idempotency [R0.2.9]
- **platform:** failed_messages DLQ with encrypted payload, failure classification and retention; crypto master key [R0.2.10]
- **platform:** jobs client over river per module schema with critical and default queues and leader-scheduled periodic jobs [R0.2.11]
- **platform:** authz port with resource-based check, embedded schema evaluator, role and placement source ports, mockery mocks [R0.2.12]
- **platform:** authn OIDC verification for client and platform realms, rate-limited JWKS, step-up acr/amr/auth_time checks, middleware [R0.2.13]
- **web:** react+vite+mantine skeleton, api client from openapi, ci step 13 [R0.9.1]
- **tenant:** tenants schema under RLS, CreateTenant/GetTenant/GetPlanLimits port, tenant service subcommand [R0.3.1]
- **device:** devices schema with validator policy, ResolveDevice port, service registration with binding event [R0.3.2]
- **deploy:** emqx device listener with jwt token auth, own-topic acl and per-client rate limit, service listener, device token subcommand [R0.3.3]
- **ingestion:** mqtt shared-subscription consumer, device resolution, aqi v1, telemetry.validated via outbox, clickhouse sink and migrations [R0.3.4]
- **monitoring:** rules schema with river queue, skeleton co2 rule seeded on binding, threshold evaluator, alert with AlertTriggered via outbox [R0.3.5]
- **notification:** notifications schema with delivery log, alerts.events consumer, email on AlertTriggered via smtp relay, mailpit testkit [R0.3.6]
- **gateway:** latest readings endpoint over strict server with generated unimplemented stubs, aggregation port over clickhouse, bearer auth, schemathesis contract step [R0.3.7]
- **monitoring:** end-to-end alert latency histogram from received_at to alert commit [R0.3.8]
- **device:** device simulator with telemetry and heartbeat over token, esp32-s3 firmware with scd41 and host-tested core [R0.3.10]
- **deploy:** keycloak realms alveola and alveola-platform with mfa level, admin service account, import in compose, testkit and staging [R0.4.1]
- **gateway:** bff login and logout with server session in redis, csrf double submit, bearer or session auth, tenant context middleware with status check, GET /me [R0.4.2]
- **tenant:** organization registration in pending verification with owner, keycloak attribute and verification email via identity, owner email confirmation to trial, idempotency keys in redis, role source for authz [R0.4.3]
- **tenant:** trial period expiry to pending payment by periodic job under tenant scanner role, tenant.status.changed with device status copy, trial device limit [R0.4.4]
- **identity:** password reset via keycloak execute-actions-email with response and timing independent of account existence [R0.4.5]
- **gateway:** support listener with platform realm token, step-up to mfa not older than 15 minutes and platform support role, step-up option for client operations [R0.4.6]
- **tenant:** invitations with role and token hash, acceptance by token under invitation reader role, invitation email via notifications.requested with sealed token [R0.4.7]
- **tenant:** member list, role change and removal with anonymization, member changed events ending sessions and disabling keycloak account [R0.4.8]
- **tenant:** last owner guard under owner row locks with explained conflict detail [R0.4.9]
- **tenant:** subscription read for owner only with trial period view, billing changes rejected for non-owner before not-implemented [R0.4.10]
- **tenant:** user limit of plan on invitation and acceptance under advisory lock, quota-exceeded 429 with exhausted limit and value, shared quota check for sites [R0.4.11]
- **tenant:** usage report against plan limits with device count from device identity, 80 percent warnings in response without blocking [R0.4.12]
- **device:** device claims with keyed hmac of claim code, batch import of unbound devices from csv with printable codes [R0.5.1]
- **device:** bind device by serial number and claim code under binder policies, plan device limit at binding, indistinguishable rejection, devices list and card [R0.5.2]
- **device:** rate limiter over redis with fixed windows and lockout, claim attempt limits by device, user, organization and address kept across failed binding, password reset limited by address [R0.5.3]
- **device:** unbind by organization admin through security definer function with new claim code in response, unbound event, claim code reset command [R0.5.4]
- **device:** device runtime presence index in redis with atomic lua sweep, mqtt heartbeat subscriber, seeding under liveness seeder role, device.status.changed via runtime outbox, device status endpoints [R0.5.5]
- **ingestion:** strict telemetry schema check with ranges and size, unknown device dead letters once per hour, broker authorization hook rejecting unbound devices and suspended tenants [R0.6.1]
- **ingestion:** aqi methodology versions selected by observed_at, continuous open ranges in version 2, startup consistency check, fuzz tests of monotonicity, continuity and scale bounds [R0.6.2]
- **ingestion:** device resolution cache in redis guarded by binding generation, invalidation on device.binding.changed, store latency histogram from broker receipt to clickhouse [R0.6.3]
- **ingestion:** delivery integrity metric of broker-accepted readings against bus position in redis, AL-INGEST-LOSS prometheus rule with promtool tests and registry check [R0.6.4]
- **aggregation:** clickhouse ttl by retention_days, hourly and daily aggregating views with own ttl, retention update on tariff change by scheduler on tenant.status.changed [R0.6.5]
- **gateway:** telemetry history with raw, hour and day resolution, no silent downgrade with allowed window in problem, available from by plan retention, mandatory tenant predicate [R0.6.6]
- **gateway:** latest readings with stale flag by device interval, active alert count via monitoring ListAlerts, aqi category, connectivity from device runtime, site filter through device registry [R0.6.7]
- **monitoring:** threshold rules crud via gateway, per-device rule quota from plan limits under advisory lock, etag versioning with if-match, rule usage in usage report, binding seed rule removed [R0.7.1]
- **monitoring:** alert id assigned only by monitoring, float32 readings compared as device decimals, alert card and journal via gateway with range, site, kind and state filters newest first [R0.7.2]
- **monitoring:** alert lifecycle transitions, deduplicator decision for sustained breach, AlertStateChanged via outbox, open alerts closed with RULE_DELETED on rule deletion [R0.7.3]
- **monitoring:** reminders for unacknowledged alerts as river jobs in rules schema scheduled in alert transaction, state check under row lock, job completion in the same transaction [R0.7.4]
- **monitoring:** alert acknowledgement via gateway under row lock, scheduled reminders cancelled in the same transaction, AlertStateChanged for notifications, idempotent repeat [R0.7.5]
- **monitoring:** automatic alert resolution on recovery confirmed beyond hysteresis for for_duration, reminders cancelled, no flapping at the threshold [R0.7.6]
- **monitoring:** device offline alert with own alert id on heartbeat timeout, closed on reconnect, all device alerts closed on unbind, hourly reminders, idempotent repeats [R0.7.7]
- **web:** login through bff, organization registration with membership polling, email verification reminder, password reset, logout with csrf [R0.9.2]
- **web:** dashboard of latest readings with aqi category, connectivity, stale flag and active alerts, 30 s refresh, empty state with binding link [R0.9.3]
- **web:** device history chart on uplot with period, raw/hour/day resolution and metric, re-request on 400 allowed resolution, aqi methodology boundary, retention notice, lazy chart chunk [R0.9.4]
- **notification:** contact channels with per-tenant envelope encryption, hmac duplicate search, masked display, account email channel, verification codes, channel fk [R0.8.1]
- **notification:** delivery table-queue in notifications river schema enqueued with the log record, critical queue and priority by severity, 1-5-15 s retry ladder, queue wait histogram [R0.8.2]
- **notification:** alert email to active organization members on account email channels, decrypted at send time, suppression of revoked channels, end-to-end latency histogram and AL-NOTIF-E2E rule, smtp.alert_recipient removed [R0.8.3]
- **notification:** pending deliveries cancelled on alert acknowledgement and resolution with job cancellation, seq guard of alert events, alert_acknowledged and alert_resolved suppression reasons [R0.8.4]
- **notification:** organization delivery log via gateway with masked recipient, channel, time, result and suppression reason, alert and site filters, null user for address recipients [R0.8.5]
- **notification:** web push channel with vapid and rfc 8291 encrypted minimal payload, push subscription as encrypted contact channel verified by pushed code, cross-border notice and consent version, push config endpoint [R0.8.6]
- **web:** device binding with claim code and unbinding with one-time new code, threshold rules with etag and defaults from device page, alert journal with filters and acknowledgement, actions by org role, lazy screens [R0.9.5]
- **web:** members with invitations, role change and removal by org role, invitation acceptance by link, plan usage with 80 % and exhausted warnings, owner-only subscription, delivery log with recipients and suppression reasons, own contact channels [R0.9.6]
- **web:** pwa with manifest, icons and own service worker precaching the build without api, install prompt, web push subscription after cross-border notice and consent, verification code from push, alert notifications opening the alert card [R0.9.7]

### Исправления

- **tenant:** r0 requirement gaps, account email sealed with tenant key and hmac lookup with expand-backfill-contract migrations, retry-after on 503, argon2id check, al-alert-e2e rule, device interval bounds [R0.10.8]

### Документация

- **repo:** set documentation aligned with the r0 implementation, data contracts, api contract 1.3.17 with 400 and 401 responses, proto port fields and comments, c4 code diagrams, tenant isolation registry and mutations, role policy by schema of relations, ci deployer role and traefik, runbook restore playbook, contract test checks undocumented codes in negative pass [R0.10.6]

### Тесты

- **platform:** testkit containers for postgres, clickhouse, redis, emqx, keycloak; CI step 11 [R0.1.6]
- **platform:** tenant isolation suite skeleton, two-tenant fixture, mutation check; CI step 12 [R0.2.6]
- **platform:** isolation suite in full r0 scope over every organization resource, indistinguishable 404 by body and response time, bus topics, mutations of gateway, authz engine and clickhouse predicate [R0.10.1]
- **repo:** end-to-end suite against a deployed stand, device simulator reading to alert and email in mailpit, make test-e2e, staging e2e ci job [R0.10.2]
- **repo:** load test of nfr-perf-4 compliance profile, device mqtt load with aligned peak and offline devices, k6 interface profile, report on nfr-perf-1 and nfr-perf-3, bus.max_workers [R0.10.3]

### Сборка

- **codegen:** oapi-codegen strict server and buf generation from contracts [R0.1.3]
- **deploy:** docker compose dev environment with postgres bootstrap [R0.1.4]
- **codegen:** bob models from schema after goose up in temporary postgres, pg.Bob executor over tenant tx [R0.2.5]
- **deploy:** helm chart of the monolith with migration hook, pdb, network policy; staging data services via cnpg, altinity, emqx; deploy-staging ci job [R0.3.9]
- **deploy:** daily backups of postgresql via barman cloud plugin and clickhouse via clickhouse-backup to s3, sse, 35-day retention with pruning of noncurrent versions, al-backup-age rule, restore script and restore drill with decryption check [R0.10.4]
- **deploy:** pilot prod with blue-green slots switched by service selector, migrations before switch, smoke via preview service, web client served by the gateway with pwa cache headers and csp, traefik ingress with cert-manager tls, prod overlay, manual deploy-prod workflow gated by staging e2e and load [R0.10.5]

### Конвейер CI

- **repo:** pipeline steps 1-4, 6-8, 10 via Makefile targets, distroless image [R0.1.5]
- **repo:** changelog from conventional commits, PR template, commit message check [R0.1.7]

### Обслуживание

- **repo:** repository layout, empty binary and Makefile skeleton [R0.1.1]
- **repo:** domain module skeletons, depguard for nested modules, golangci-lint v2 config [R0.1.2]

