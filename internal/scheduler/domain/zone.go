package domain

import (
	"time"
	// База часовых поясов встроена в бинарь: в образе distroless файлов
	// /usr/share/zoneinfo может не оказаться, и LoadLocation упал бы при
	// запуске, а не при сборке.
	_ "time/tzdata"
)

// Moscow — зона расписаний планировщика (10k/03, timezoneRule:
// Europe/Moscow, заданная явно, а не UTC и не зона контейнера).
var Moscow = mustLoad("Europe/Moscow")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic("scheduler: часовой пояс " + name + ": " + err.Error())
	}
	return loc
}
