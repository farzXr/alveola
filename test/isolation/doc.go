// Package isolation — обязательный набор изоляционных тестов, шаг 12
// конвейера CI (10-test-strategy.md, раздел 5; tenant-isolation.md,
// раздел 6; 11-cicd-and-environments.md, раздел 2). Блокирует слияние без
// исключений (BR-4, NFR-SEC-2). История US-804, требования FR-10, FR-51,
// NFR-SEC-2; полный объём R0 — R0.10.1.
//
// Тесты собираются с тегом isolation: make test-isolation. Мутационная
// проверка набора — make mutate-isolation (scripts/mutate-isolation.sh).
//
// Соответствие шагов 10-test-strategy.md, раздел 5, и файлов набора
// (нумерация tenant-isolation.md, раздел 6, отличается: её шаги 5–8 —
// шаги 5, 9, 8 здесь):
//
//	шаг 1 (два арендатора с ресурсами)   testkit.TwoTenants, stack_test.go
//	шаги 2–3 (чужое — 404)               step2_resources_test.go, step2_gateway_test.go
//	шаг 4 (неразличимость тела)          assertIndistinguishable (stack_test.go)
//	шаг 4 (неразличимость времени)       step4_timing_test.go, timing_test.go
//	шаг 5 (хранилище, BYPASSRLS)         step5_storage_test.go
//	шаг 6 (шина: топики и потребители)   step6_bus_test.go; Kafka — step6_kafka_test.go (R2.2.1)
//	шаг 7 (слои защиты по отдельности)   step7_layers_test.go, mutate-isolation.sh
//	шаг 8 (утечка через пул)             step8_pool_test.go
//	шаг 9 (реестр служебных ролей)       step9_registry_test.go
//	шаг 10 (изоляция площадок внутри     step10_sites_test.go, testkit.SiteLayer (R1.3.10)
//	        организации)
//	шаг 11 (канал доставки)              step11_delivery_test.go (R1.3.10)
//	шаг 12 (рассогласование домена и     step12_drift_test.go (R1.3.4; роли на площадках —
//	        движка авторизации)          R1.3.6)
//
// Мутации слоя площадок (authz-site, gateway-site-filter,
// recipients-scope) роняют шаги 10 и 11 (R1.3.10).
//
// Клиентский API проверяется на стенде stack: Gateway поверх настоящих
// модулей над базой с фикстурой двух организаций, ClickHouse и Redis.
// Слои защиты — сверка организации в Gateway (tenantctx), решение движка
// авторизации, RLS в PostgreSQL и обязательный предикат tenant_id в
// ClickHouse — проверяются каждый так, чтобы остальные его не
// страховали; мутация каждого слоя обязана уронить набор.
//
// Каждая задача, добавляющая таблицу организации, добавляет её строки в
// фикстуру testkit.TwoTenants; проверки шагов 5 и 8 находят таблицы по
// каталогу сами. Задача, создающая таблицу строки реестра, добавляет
// проверку этой строки в registry (step9_registry_test.go). Задача,
// реализующая операцию Gateway с {orgId}, добавляет её в orgOperations
// (step7_layers_test.go; без этого TestStep7_OperationListIsComplete
// падает), а операцию над ресурсом по прямому идентификатору — ещё и в
// directProbes (step2_resources_test.go).
package isolation
