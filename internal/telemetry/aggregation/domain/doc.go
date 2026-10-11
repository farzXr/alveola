// Package domain — сущности, инварианты и чистые функции модуля telemetry/aggregation.
// Не импортирует ни адаптеры, ни инфраструктуру — ни platform/pg, ни
// platform/msgbus, ни драйверы (правило domain-purity в .golangci.yml).
package domain
