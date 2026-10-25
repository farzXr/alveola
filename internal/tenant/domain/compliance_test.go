package domain

import (
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// calendarDaysEnd — конец n-го календарного дня после дня получения
// запроса: срок течёт со следующего дня (ГК РФ, ст. 191), день — по
// часовому поясу субъекта.
func calendarDaysEnd(received time.Time, n int) time.Time {
	d := time.Date(received.Year(), received.Month(), received.Day(), 0, 0, 0, 0, received.Location())
	return d.AddDate(0, 0, n+1)
}

// NFR-COMPL-1 (R1.8.4): срок, который система записывает в заявку
// (due_at), не позже законного либо договорного при подаче в любой день
// недели и час, в любом часовом поясе РФ:
//   - сведения об обработке своих данных (выгрузка субъекта) — 10 рабочих
//     дней (152-ФЗ, ст. 14; tenthWorkingDayEnd — R1.5.5);
//   - уничтожение своих данных — 30 дней (ст. 21);
//   - выгрузка и удаление данных организации — 30 дней (договорный срок,
//     FR-46, FR-47).
//
// Перебор — два года с шагом 7 ч (все дни недели и часы суток, концы
// месяцев и года) для поясов UTC+2 … UTC+12. Регрессия к
// дефекту R1.5.5: при сроке выгрузки 14 суток тест падает на первой
// подаче в субботу.
func TestNFRCOMPL1_DataRequestTermsWithinLegalTerms(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(2, 0, 0)
	checked := 0
	for offset := 2; offset <= 12; offset++ {
		zone := time.FixedZone("UTC+"+strconv.Itoa(offset), offset*60*60)
		for at := start; at.Before(end); at = at.Add(7 * time.Hour) {
			local := at.In(zone)
			user := uuid.New()
			exp := NewSubjectDataRequest(uuid.New(), uuid.New(), DataRequestExport, user, at)
			del := NewSubjectDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, user, at)
			orgExp := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, user, at)
			orgDel := NewDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, user, at)
			cases := []struct {
				name  string
				due   time.Time
				limit time.Time
			}{
				{"сведения об обработке (ст. 14, 10 рабочих дней)", exp.DueAt, tenthWorkingDayEnd(local)},
				{"уничтожение по запросу субъекта (ст. 21, 30 дней)", del.DueAt, calendarDaysEnd(local, 30)},
				{"выгрузка данных организации (договор, 30 дней)", orgExp.DueAt, calendarDaysEnd(local, 30)},
				{"удаление данных организации (договор, 30 дней)", orgDel.DueAt, calendarDaysEnd(local, 30)},
			}
			for _, c := range cases {
				if c.due.After(c.limit) {
					t.Fatalf("%s, подача %s (%s): срок %s позже предельного %s", c.name,
						local.Format("Mon 2006-01-02 15:04"), zone, c.due.In(zone).Format(time.RFC3339), c.limit.Format(time.RFC3339))
				}
			}
			checked++
		}
	}
	assert.Greater(t, checked, 11*2400, "перебор подач")
}

// Сроки разведены явно (NFR-COMPL-1): законный срок сведений короче
// договорного, и заявка субъекта не получает срок заявки организации.
func TestNFRCOMPL1_TermsSeparated(t *testing.T) {
	t.Parallel()
	require.Less(t, SubjectExportTerm, OrganizationRequestTerm)
	require.LessOrEqual(t, SubjectDeletionTerm, 30*24*time.Hour)
	at := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	exp := NewSubjectDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), at)
	org := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), at)
	assert.Equal(t, SubjectExportTerm, exp.DueAt.Sub(exp.RequestedAt))
	assert.Equal(t, OrganizationRequestTerm, org.DueAt.Sub(org.RequestedAt))
}

// Самопроверка счёта календарных дней: без неё перебор выше проверял бы
// неверный предел.
func TestCalendarDaysEnd(t *testing.T) {
	t.Parallel()
	msk := time.FixedZone("MSK", 3*60*60)
	// Подача 25 октября в 23:30 по Москве: 30-й день после — 24 ноября,
	// конец дня — 25 ноября 00:00 по Москве.
	got := calendarDaysEnd(time.Date(2026, 10, 25, 23, 30, 0, 0, msk), 30)
	assert.Equal(t, time.Date(2026, 11, 25, 0, 0, 0, 0, msk), got)
}
