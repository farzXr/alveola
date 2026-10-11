# Список источников

**Назначение документа.** Единый перечень нормативных, стандартизующих и
технических источников, на которые опираются проектные решения комплекта.
Оформление — по ГОСТ Р 7.0.100–2018 «Библиографическая запись.
Библиографическое описание».

**Зачем он нужен отдельным документом.** Ссылки на источники встречаются в
семнадцати документах комплекта, и в каждом приводить полные реквизиты
избыточно. В тексте документов используется краткая форма (например,
«152-ФЗ», «ГОСТ 30494-2011»), а полное описание с реквизитами — здесь.
Раздел «Обозначения и сокращения» пояснительной записки строится из этого
перечня и из [глоссария](SA/07-glossary.md).

**Как читать нумерацию.** Номер в квадратных скобках — постоянный
идентификатор источника внутри комплекта. Он не меняется при добавлении
новых источников: новые дописываются в конец своего раздела с очередным
номером. Ссылки в тексте документов приводятся в виде `[12]`.

---

## 1. Нормативные правовые акты Российской Федерации

**[1]** Российская Федерация. Законы. О персональных данных :
Федеральный закон № 152-ФЗ : [принят Государственной Думой 8 июля
2006 года : одобрен Советом Федерации 14 июля 2006 года]. — Текст :
электронный // Официальный интернет-портал правовой информации. — URL:
http://pravo.gov.ru (дата обращения: 15.05.2026).

*Применяется:* [08-threat-model-and-data-protection.md](phases/phase-c-reliability-and-security/08-threat-model-and-data-protection.md)
(разделы 5, 6), [15-tos-dpa-structure.md](phases/phase-e-commercial/15-tos-dpa-structure.md),
требования FR-46, FR-47, FR-48, NFR-COMPL-1.

**[2]** Российская Федерация. Законы. Об обеспечении единства измерений :
Федеральный закон № 102-ФЗ : [принят Государственной Думой 11 июня
2008 года]. — Текст : электронный // Официальный интернет-портал правовой
информации. — URL: http://pravo.gov.ru (дата обращения: 15.05.2026).

*Применяется:* обоснование оговорки «изделие не является средством
измерений» — [01-vision-and-scope.md](phases/phase-a-business-foundation/01-vision-and-scope.md),
[15-tos-dpa-structure.md](phases/phase-e-commercial/15-tos-dpa-structure.md).
Из статьи 1 следует, что измерения в целях, перечисленных в пункте 3
(в том числе при осуществлении государственного контроля), выполняются
средствами измерений утверждённого типа; изделие к таким не относится, и
его показания не могут служить доказательством соблюдения нормативов.

**[3]** Российская Федерация. Законы. О закупках товаров, работ, услуг
отдельными видами юридических лиц : Федеральный закон № 223-ФЗ :
[принят Государственной Думой 8 июля 2011 года]. — Текст : электронный //
Официальный интернет-портал правовой информации. — URL:
http://pravo.gov.ru (дата обращения: 15.05.2026).

**[4]** Российская Федерация. Законы. О контрактной системе в сфере
закупок товаров, работ, услуг для обеспечения государственных и
муниципальных нужд : Федеральный закон № 44-ФЗ : [принят Государственной
Думой 22 марта 2013 года]. — Текст : электронный // Официальный
интернет-портал правовой информации. — URL: http://pravo.gov.ru (дата
обращения: 15.05.2026).

*Применяются [3] и [4]:* обоснование требования BR-1a (оплата по счёту и
договору) — [02-brd.md](phases/phase-a-business-foundation/02-brd.md),
[14-pricing-model.md](phases/phase-e-commercial/14-pricing-model.md).
Организации, закупающие по этим законам, не могут оплатить подписку
банковской картой, поэтому сегменты «школы» и «медицинские учреждения»
несовместимы с единственным способом оплаты.

**[5]** Российская Федерация. Законы. О бухгалтерском учёте :
Федеральный закон № 402-ФЗ : [принят Государственной Думой 22 ноября
2011 года]. — Текст : электронный // Официальный интернет-портал правовой
информации. — URL: http://pravo.gov.ru (дата обращения: 15.05.2026).

*Применяется:* обоснование исключения учётных документов из области
удаления по требованию субъекта данных —
[07-data-request-executor.puml](diagrams/11-c4-code/10k-scheduler/07-data-request-executor.puml),
[15-tos-dpa-structure.md](phases/phase-e-commercial/15-tos-dpa-structure.md).

**[6]** Российская Федерация. Законы. О применении контрольно-кассовой
техники при осуществлении расчётов в Российской Федерации : Федеральный
закон № 54-ФЗ : [принят Государственной Думой 14 июня 2003 года]. —
Текст : электронный // Официальный интернет-портал правовой
информации. — URL: http://pravo.gov.ru (дата обращения: 15.05.2026).

**[7]** Об утверждении требований к защите персональных данных при их
обработке в информационных системах персональных данных :
постановление Правительства Российской Федерации от 1 ноября 2012 г.
№ 1119. — Текст : электронный // Официальный интернет-портал правовой
информации. — URL: http://pravo.gov.ru (дата обращения: 15.05.2026).

*Применяется:* определение уровня защищённости УЗ-4 —
[08-threat-model-and-data-protection.md](phases/phase-c-reliability-and-security/08-threat-model-and-data-protection.md),
раздел 6.

**[8]** Об утверждении Состава и содержания организационных и технических
мер по обеспечению безопасности персональных данных при их обработке в
информационных системах персональных данных : приказ ФСТЭК России от
18 февраля 2013 г. № 21. — Текст : электронный // Официальный сайт ФСТЭК
России. — URL: https://fstec.ru (дата обращения: 15.05.2026).

*Применяется:* перечень групп мер (ИАФ, УПД, ОПС, ЗНИ, РСБ, АВЗ, СОВ,
АНЗ, ОЦЛ, ОДТ, ЗИС, ИНЦ, УКФ) и их сопоставление с мерами модели угроз —
[08-threat-model-and-data-protection.md](phases/phase-c-reliability-and-security/08-threat-model-and-data-protection.md),
раздел 6.

**[9]** Методика оценки угроз безопасности информации : утверждена ФСТЭК
России 5 февраля 2021 г. — Текст : электронный // Официальный сайт ФСТЭК
России. — URL: https://fstec.ru (дата обращения: 15.05.2026).

*Применяется:* структура модели угроз (негативные последствия, объекты
воздействия, источники угроз, способы реализации) —
[08-threat-model-and-data-protection.md](phases/phase-c-reliability-and-security/08-threat-model-and-data-protection.md),
раздел 6.4.

**[10]** Об утверждении гигиенических нормативов и требований к
обеспечению безопасности и (или) безвредности для человека факторов среды
обитания : СанПиН 1.2.3685-21 : утверждены постановлением Главного
государственного санитарного врача Российской Федерации от 28 января
2021 г. № 2. — Текст : электронный // Официальный интернет-портал
правовой информации. — URL: http://pravo.gov.ru (дата обращения:
15.05.2026).

*Применяется:* нормативная основа точек перелома по температуре и
относительной влажности —
[06-data-contracts.md](phases/phase-b-requirements-and-contracts/06-data-contracts.md),
раздел 5.

---

## 2. Стандарты

**[11]** ГОСТ 30494-2011. Здания жилые и общественные. Параметры
микроклимата в помещениях : межгосударственный стандарт : введён в
действие в качестве национального стандарта Российской Федерации
1 января 2013 г. — Москва : Стандартинформ, 2013. — 12 с.

*Применяется:* категории оптимальных и допустимых параметров
микроклимата, на которых построена шкала отклонения от комфорта —
[06-data-contracts.md](phases/phase-b-requirements-and-contracts/06-data-contracts.md),
раздел 5.

**[12]** ГОСТ 34.602-2020. Информационные технологии. Комплекс стандартов
на автоматизированные системы. Техническое задание на создание
автоматизированной системы : межгосударственный стандарт. — Москва :
Стандартинформ, 2020. — 16 с.

*Применяется:* структура технического задания и таблица соответствия
разделов комплекта разделам стандарта —
[03-srs.md](phases/phase-b-requirements-and-contracts/03-srs.md),
приложение.

**[13]** ГОСТ 7.32-2017. Система стандартов по информации, библиотечному
и издательскому делу. Отчёт о научно-исследовательской работе. Структура
и правила оформления : межгосударственный стандарт. — Москва :
Стандартинформ, 2017. — 27 с.

*Применяется:* структура пояснительной записки, оформление разделов
«Обозначения и сокращения» и «Список использованных источников».

**[14]** ГОСТ Р 7.0.100-2018. Система стандартов по информации,
библиотечному и издательскому делу. Библиографическая запись.
Библиографическое описание. Общие требования и правила составления :
национальный стандарт Российской Федерации. — Москва : Стандартинформ,
2018. — 124 с.

*Применяется:* оформление настоящего списка.

**[15]** ISO/IEC/IEEE 29148:2018. Systems and software engineering — Life
cycle processes — Requirements engineering. — Geneva : ISO, 2018. —
104 p.

*Применяется:* структура спецификации требований и правила их
формулирования (проверяемость, единственность, трассируемость) —
[03-srs.md](phases/phase-b-requirements-and-contracts/03-srs.md).
Этот стандарт заменил IEEE 830-1998, на который ссылалась первая
редакция документа.

**[16]** ISO/IEC 25010:2011. Systems and software engineering — Systems
and software Quality Requirements and Evaluation (SQuaRE) — System and
software quality models. — Geneva : ISO, 2011. — 34 p.

*Применяется:* классификация нефункциональных требований по
характеристикам качества.

**[17]** EN 16798-1:2019. Energy performance of buildings — Ventilation
for buildings — Part 1: Indoor environmental input parameters. —
Brussels : CEN, 2019. — 78 p.

**[18]** ANSI/ASHRAE Standard 62.1-2022. Ventilation and Acceptable
Indoor Air Quality. — Atlanta : ASHRAE, 2022. — 100 p.

*Применяются [17] и [18]:* категории качества воздуха по концентрации
CO₂ и обоснование порога 1000 ppm как границы приемлемого —
[06-data-contracts.md](phases/phase-b-requirements-and-contracts/06-data-contracts.md),
раздел 5. Оба документа не являются обязательными в Российской
Федерации и используются как источник методики, а не как норматив.

---

## 3. Технические спецификации (RFC и аналогичные)

**[19]** Fielding R., Nottingham M., Reschke J. HTTP Semantics :
RFC 9110. — Internet Engineering Task Force, 2022. — 194 p. — URL:
https://www.rfc-editor.org/rfc/rfc9110 (дата обращения: 15.05.2026).

**[20]** Nottingham M., Wilde E., Dalal S. Problem Details for HTTP APIs :
RFC 9457. — Internet Engineering Task Force, 2023. — 24 p. — URL:
https://www.rfc-editor.org/rfc/rfc9457 (дата обращения: 15.05.2026).

*Применяется:* формат ответа об ошибке —
[05-api-contracts-overview.md](phases/phase-b-requirements-and-contracts/05-api-contracts-overview.md),
[alveola-api.yaml](phases/phase-b-requirements-and-contracts/api/alveola-api.yaml).
Этот документ заменил RFC 7807, на который ссылалась первая редакция.

**[21]** Thomson M., Damaggio E., Raymor B. Generic Event Delivery Using
HTTP Push : RFC 8030. — Internet Engineering Task Force, 2016. — 45 p. —
URL: https://www.rfc-editor.org/rfc/rfc8030 (дата обращения: 15.05.2026).

**[22]** Thomson M. Message Encryption for Web Push : RFC 8291. —
Internet Engineering Task Force, 2017. — 13 p. — URL:
https://www.rfc-editor.org/rfc/rfc8291 (дата обращения: 15.05.2026).

**[23]** Thomson M., Beverloo P. Voluntary Application Server
Identification (VAPID) for Web Push : RFC 8292. — Internet Engineering
Task Force, 2017. — 14 p. — URL: https://www.rfc-editor.org/rfc/rfc8292
(дата обращения: 15.05.2026).

*Применяются [21]–[23]:* обоснование вывода о том, что доставка Web Push
является трансграничной передачей. Адрес доставки выдаёт браузер
(RFC 8030, раздел 4), и он указывает на службу производителя браузера;
содержимое при этом недоступно посреднику (RFC 8291) —
[05-push-provider-selector.puml](diagrams/11-c4-code/10d-notifications/05-push-provider-selector.puml),
[08-threat-model-and-data-protection.md](phases/phase-c-reliability-and-security/08-threat-model-and-data-protection.md),
раздел 5.7.

**[24]** Jones M., Bradley J., Sakimura N. JSON Web Token (JWT) :
RFC 7519. — Internet Engineering Task Force, 2015. — 30 p. — URL:
https://www.rfc-editor.org/rfc/rfc7519 (дата обращения: 15.05.2026).

**[25]** Jones M., Hildebrand J. Authentication Method Reference Values :
RFC 8176. — Internet Engineering Task Force, 2017. — 12 p. — URL:
https://www.rfc-editor.org/rfc/rfc8176 (дата обращения: 15.05.2026).

*Применяется:* допустимые значения утверждения о применённых методах
аутентификации —
[06-mfa-claim-verifier.puml](diagrams/11-c4-code/10g-identity-access/06-mfa-claim-verifier.puml).
Значения вида «pwd+otp», встречавшиеся в первой редакции, стандартом не
предусмотрены.

**[26]** Bradley J., Meyer S., Campbell B. OAuth 2.0 Step Up
Authentication Challenge Protocol : RFC 9470. — Internet Engineering
Task Force, 2023. — 14 p. — URL: https://www.rfc-editor.org/rfc/rfc9470
(дата обращения: 15.05.2026).

*Применяется:* механизм повышения уровня аутентификации для
административных операций.

**[27]** Sakimura N., Bradley J., Jones M., de Medeiros B., Mortimore C.
OpenID Connect Core 1.0. — OpenID Foundation, 2014. — URL:
https://openid.net/specs/openid-connect-core-1_0.html (дата обращения:
15.05.2026).

**[28]** Cooper D., Santesson S., Farrell S. [et al.]. Internet X.509
Public Key Infrastructure Certificate and Certificate Revocation List
(CRL) Profile : RFC 5280. — Internet Engineering Task Force, 2008. —
151 p. — URL: https://www.rfc-editor.org/rfc/rfc5280 (дата обращения:
15.05.2026).

**[29]** Nystrom M., Kaliski B. PKCS #10: Certification Request Syntax
Specification Version 1.7 : RFC 2986. — Internet Engineering Task Force,
2000. — 14 p. — URL: https://www.rfc-editor.org/rfc/rfc2986 (дата
обращения: 15.05.2026).

*Применяются [28] и [29]:* формат запроса на сертификат, проверка его
подписи и профиль списка отзыва —
[02-certificate-issuer.puml](diagrams/11-c4-code/10f-device-provisioning-identity/02-certificate-issuer.puml),
[05-crl-publisher.puml](diagrams/11-c4-code/10f-device-provisioning-identity/05-crl-publisher.puml).

**[30]** W3C Trace Context : W3C Recommendation. — World Wide Web
Consortium, 2021. — URL: https://www.w3.org/TR/trace-context/ (дата
обращения: 15.05.2026).

**[31]** OASIS. MQTT Version 5.0 : OASIS Standard. — 2019. — 137 p. —
URL: https://docs.oasis-open.org/mqtt/mqtt/v5.0/mqtt-v5.0.html (дата
обращения: 15.05.2026).

**[32]** West M., Goodwin M. Cookies: HTTP State Management Mechanism :
Internet-Draft draft-ietf-httpbis-rfc6265bis. — Internet Engineering
Task Force, 2024. — URL:
https://datatracker.ietf.org/doc/draft-ietf-httpbis-rfc6265bis/ (дата
обращения: 15.05.2026).

*Применяется:* правила префикса `__Host-` и режимов межсайтовой
отправки cookie —
[03-bff-session-manager.puml](diagrams/11-c4-code/10a-gateway/03-bff-session-manager.puml).
Документ имеет статус проекта, но именно он описывает префиксы
имён, отсутствующие в RFC 6265; ссылка на проект оговаривается явно.

---

## 4. Книги и статьи

**[33]** Эванс Э. Предметно-ориентированное проектирование (DDD) :
структуризация сложных программных систем / Эрик Эванс ; перевод с
английского. — Москва : Вильямс, 2011. — 448 с. — ISBN
978-5-8459-1597-9.

*Применяется:* выделение ограниченных контекстов и карта контекстов —
[06-ddd-bounded-contexts.puml](diagrams/06-ddd-bounded-contexts.puml),
[07-ddd-context-map.puml](diagrams/07-ddd-context-map.puml).

**[34]** Vernon V. Implementing Domain-Driven Design. — Boston :
Addison-Wesley, 2013. — 656 p. — ISBN 978-0-321-83457-7.

**[35]** Kleppmann M. Designing Data-Intensive Applications: The Big
Ideas Behind Reliable, Scalable, and Maintainable Systems. — Sebastopol :
O'Reilly Media, 2017. — 616 p. — ISBN 978-1-449-37332-0.

*Применяется:* шаблон исходящей таблицы, ограждающие номера при аренде,
свойства журналов событий —
[transactional-outbox.puml](diagrams/11-c4-code/00-cross-cutting/transactional-outbox.puml),
[02-single-run-guard.puml](diagrams/11-c4-code/10k-scheduler/02-single-run-guard.puml).

**[36]** Newman S. Building Microservices: Designing Fine-Grained
Systems. — 2nd ed. — Sebastopol : O'Reilly Media, 2021. — 616 p. — ISBN
978-1-492-03402-5.

**[37]** Brown S. Software Architecture for Developers. Volume 2:
Visualise, document and explore your software architecture. — Leanpub,
2023. — URL: https://leanpub.com/visualising-software-architecture (дата
обращения: 15.05.2026).

*Применяется:* модель C4 и правила построения уровней 1–4 —
[10-c4-component/README.md](diagrams/10-c4-component/README.md) и
[11-c4-code/README.md](diagrams/11-c4-code/README.md).

**[38]** Beyer B., Jones C., Petoff J., Murphy N. R. Site Reliability
Engineering: How Google Runs Production Systems. — Sebastopol : O'Reilly
Media, 2016. — 552 p. — ISBN 978-1-491-92912-4.

**[39]** Beyer B., Murphy N. R., Rensin D. K. [et al.]. The Site
Reliability Workbook: Practical Ways to Implement SRE. — Sebastopol :
O'Reilly Media, 2018. — 512 p. — ISBN 978-1-492-02950-2.

*Применяются [38] и [39]:* бюджет ошибок и оповещение по скорости его
расходования в нескольких окнах —
[07-slo-catalog.md](phases/phase-c-reliability-and-security/07-slo-catalog.md).

**[40]** Nygard M. T. Release It! Design and Deploy Production-Ready
Software. — 2nd ed. — Raleigh : Pragmatic Bookshelf, 2018. — 376 p. —
ISBN 978-1-680-50239-8.

*Применяется:* размыкатель цепи, ограничение параллелизма, поведение при
отказе зависимости.

**[41]** Birolini A. Reliability Engineering: Theory and Practice. —
8th ed. — Berlin : Springer, 2017. — 642 p. — ISBN 978-3-662-54208-8.

*Применяется:* модель общих причин отказа (β-фактор), расчёт готовности
резервированных структур и схем «k из n» —
[09-reliability-model.md](phases/phase-c-reliability-and-security/09-reliability-model.md).

---

## 5. Документация используемых продуктов

Ссылки приводятся на разделы, из которых взяты ограничения, положенные в
основу проектных решений, — а не на продукты целиком.

**[42]** PostgreSQL 18 Documentation. Chapter 5.9. Row Security
Policies. — The PostgreSQL Global Development Group, 2025. — URL:
https://www.postgresql.org/docs/18/ddl-rowsecurity.html (дата обращения:
15.05.2026).

*Применяется:* поведение политик при `FORCE ROW LEVEL SECURITY`,
раздельные условия `USING` и `WITH CHECK`, неприменимость политик к
владельцу таблицы —
[tenant-isolation.md](diagrams/11-c4-code/00-cross-cutting/tenant-isolation.md).

**[43]** ClickHouse Documentation. ReplacingMergeTree. — ClickHouse,
Inc., 2025. — URL:
https://clickhouse.com/docs/en/engines/table-engines/mergetree-family/replacingmergetree
(дата обращения: 15.05.2026).

*Применяется:* отложенность схлопывания дубликатов и требование оговорки
`FINAL` либо устойчивой к дубликату агрегации —
[09-clickhouse-writer.puml](diagrams/11-c4-code/10b-telemetry-ingestion/09-clickhouse-writer.puml),
[05-query-builder.puml](diagrams/11-c4-code/10i-telemetry-aggregation/05-query-builder.puml).

**[44]** RabbitMQ Documentation. Quorum Queues. — Broadcom, 2025. — URL:
https://www.rabbitmq.com/docs/quorum-queues (дата обращения:
15.05.2026).

*Применяется:* несовместимость кворумных очередей с приоритетами
сообщений и режим переноса в очередь неразобранных «не менее одного
раза» (решение Р-12) —
[13a-technology-stack.md](phases/phase-d-development-and-ops/13a-technology-stack.md),
раздел 4.2.

**[45]** Apache Kafka Documentation. Design. — The Apache Software
Foundation, 2025. — URL: https://kafka.apache.org/documentation/#design
(дата обращения: 15.05.2026).

*Применяется:* гарантии порядка внутри партиции и их отсутствие между
топиками — обоснование объединения событий тревог в один топик —
[06-data-contracts.md](phases/phase-b-requirements-and-contracts/06-data-contracts.md),
раздел 3.

**[46]** EMQX Documentation. Licensing. — EMQ Technologies, 2025. —
URL: https://docs.emqx.com/en/emqx/latest/ (дата обращения: 15.05.2026).

*Применяется:* условия лицензии открытой редакции брокера и вытекающие
из них варианты А, Б, В открытого вопроса ОВ-8 —
[13a-technology-stack.md](phases/phase-d-development-and-ops/13a-technology-stack.md),
раздел 4.3.

**[47]** Permify Documentation. Modeling Authorization. — Permify, 2025. —
URL: https://docs.permify.co/ (дата обращения: 15.05.2026).

**[48]** Keycloak Documentation. Server Administration Guide. Identity
Brokering. — Red Hat, 2025. — URL:
https://www.keycloak.org/docs/latest/server_admin/ (дата обращения:
15.05.2026).

*Применяется:* ограничения отображения атрибутов внешнего поставщика и
потоки первого входа —
[05-sso-broker-config.puml](diagrams/11-c4-code/10g-identity-access/05-sso-broker-config.puml).

**[49]** Go Documentation. Package net/http. ServeMux patterns. — The Go
Authors, 2025. — URL: https://pkg.go.dev/net/http#ServeMux (дата
обращения: 15.05.2026).

**[50]** OpenTelemetry Specification. Sampling. — Cloud Native Computing
Foundation, 2025. — URL:
https://opentelemetry.io/docs/specs/otel/trace/sdk/#sampling (дата
обращения: 15.05.2026).

*Применяется:* обоснование выбора хвостового сэмплирования —
[13a-technology-stack.md](phases/phase-d-development-and-ops/13a-technology-stack.md),
раздел 7.

---

## 6. Собственные публикации автора

**[51]** *Реквизиты статьи автора о модели отказоустойчивости
подставляются при сдаче:* фамилия и инициалы, название статьи, название
издания, год, том, номер, страницы, DOI при наличии.

*Связь с комплектом:* [09-reliability-model.md](phases/phase-c-reliability-and-security/09-reliability-model.md)
развивает изложенный в статье подход к расчёту готовности с учётом общих
причин отказа. Численные значения в модели пересчитаны относительно
статьи: исправлены разложение выражения для готовности резервированной
структуры и коэффициент, определяющий вклад общих причин.

---

## Лист регистрации изменений

| Версия | Изменение |
|---|---|
| 1.0 | Документ создан. Прежде комплект не содержал ни одной ссылки на литературу и нормативные акты с реквизитами: нормативы упоминались краткими обозначениями, а источники методики расчёта индекса качества воздуха, исходные данные для расчёта надёжности и ограничения используемых продуктов не были указаны вовсе |
