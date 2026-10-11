package clock

import (
	"sync"
	"time"
)

// Clock — источник текущего момента.
type Clock interface {
	// Now возвращает текущий момент в UTC (00-conventions.md, раздел 6).
	Now() time.Time
}

// System — системные часы.
type System struct{}

// Now возвращает системное время в UTC.
func (System) Now() time.Time { return time.Now().UTC() }

// Fake — управляемые часы для тестов: время стоит, пока тест не сдвинет
// его явно. Безопасен для конкурентного использования: проверяемый код
// часто читает время из других горутин.
type Fake struct {
	mu  sync.Mutex
	now time.Time
}

// NewFake возвращает часы, показывающие t (в UTC).
func NewFake(t time.Time) *Fake {
	return &Fake{now: t.UTC()}
}

// Now возвращает установленный момент.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Advance сдвигает часы вперёд на d. Отрицательный сдвиг допустим —
// им проверяется поведение при переводе системных часов назад.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// Set устанавливает момент t (в UTC).
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t.UTC()
}

// Проверка на этапе компиляции.
var (
	_ Clock = System{}
	_ Clock = (*Fake)(nil)
)
