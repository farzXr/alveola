// Package port — публичная граница модуля tenant (контекст «Tenant Management»):
// входящие интерфейсы, повторяющие alveola.tenant.v1.TenantService,
// и типы публикуемых событий в events.go. Другие модули импортируют
// только этот пакет (go-module-structure.md, раздел 2.1;
// 00-conventions.md, раздел 2.2).
package port
