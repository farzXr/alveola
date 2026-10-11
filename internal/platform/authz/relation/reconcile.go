package relation

import (
	"slices"
	"strings"
)

// State — кортежи по ячейкам (ключ упорядочивания → кортежи ячейки):
// желаемое состояние из таблиц модуля либо фактическое — из движка.
type State map[string][]Tuple

// Add добавляет кортеж t в ячейку key.
func (s State) Add(key string, t Tuple) { s[key] = append(s[key], t) }

// Drift — ячейка, в которой желаемое и фактическое расходятся.
type Drift struct {
	Key     string
	Desired []Tuple
	Actual  []Tuple
}

// Wider — движок даёт больше прав, чем источник истины: в ячейке есть
// кортеж, которого быть не должно. Такое расхождение устраняется в
// первую очередь (13-runbook.md, плейбук 4.16, шаг 2).
func (d Drift) Wider() bool {
	for _, a := range d.Actual {
		if !slices.ContainsFunc(d.Desired, func(t Tuple) bool { return t == a }) {
			return true
		}
	}
	return false
}

// Compare — ячейки, где наборы кортежей желаемого и фактического
// состояний различаются; ячейки из skip (с неопубликованными записями
// outbox — изменение ещё в пути) пропускаются. Порядок — по ключу.
func Compare(desired, actual State, skip map[string]bool) []Drift {
	keys := map[string]bool{}
	for k := range desired {
		keys[k] = true
	}
	for k := range actual {
		keys[k] = true
	}
	var out []Drift
	for k := range keys {
		if skip[k] || sameSet(desired[k], actual[k]) {
			continue
		}
		out = append(out, Drift{Key: k, Desired: desired[k], Actual: actual[k]})
	}
	slices.SortFunc(out, func(a, b Drift) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func sameSet(a, b []Tuple) bool {
	if len(a) != len(b) {
		return false
	}
	for _, t := range a {
		if !slices.Contains(b, t) {
			return false
		}
	}
	return true
}
