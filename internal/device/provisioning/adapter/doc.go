// Package adapter объединяет адаптеры модуля device/provisioning: входящий (grpcin) и
// исходящие (repo, bus и другие) в подкаталогах. Реализации подставляются
// в cmd/; потребитель не импортирует адаптер напрямую.
package adapter
