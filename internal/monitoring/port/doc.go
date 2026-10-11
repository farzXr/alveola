// Package port — публичная граница модуля monitoring (контекст «Monitoring & Rules»):
// входящие интерфейсы, повторяющие alveola.monitoringrules.v1.MonitoringRulesService,
// и типы публикуемых событий в events.go. Другие модули импортируют
// только этот пакет (go-module-structure.md, раздел 2.1;
// 00-conventions.md, раздел 2.2).
package port
