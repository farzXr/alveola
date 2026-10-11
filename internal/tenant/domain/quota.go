package domain

import (
	"errors"
	"fmt"
)

// QuotaResource — ресурс с пределом тарифа (FR-11a). Значения совпадают с
// перечнем resource поля quota ответа 429 контракта (схема QuotaProblem).
type QuotaResource string

// Ресурсы с пределом тарифа. Устройства считает их владелец — Device
// Identity (решение Р-11), пользователей и площадки — этот модуль: их
// таблицы — в схеме tenants (10e/07-quota-service.puml).
const (
	QuotaDevices QuotaResource = "devices"
	QuotaUsers   QuotaResource = "users"
	QuotaSites   QuotaResource = "sites"
)

// ErrQuotaExceeded — операция превысила бы предел тарифа (FR-11a).
var ErrQuotaExceeded = errors.New("tenant: исчерпан предел тарифа")

// WarningPercent — порог предупреждения о приближении к пределу: 80 %
// (FR-12; 14-pricing-model.md, раздел 4, п. 1).
const WarningPercent = 80

// Usage — занятое и действующий предел ресурса (QuotaCheckResponse
// tenant.proto без allowed: разрешение — Allows).
type Usage struct {
	Resource QuotaResource
	// Current — занято сейчас.
	Current int32
	// Limit — предел тарифа с учётом неистёкшего расширения (FR-45).
	Limit int32
	// Overridden — предел взят из индивидуального расширения.
	Overridden bool
}

// Allows сообщает, помещается ли ещё additional единиц ресурса: занятое
// после операции не больше предела. При 100 % блокируется только
// добавление нового — существующее работает (14-pricing-model.md,
// раздел 4, п. 2).
func (u Usage) Allows(additional int32) bool {
	return int64(u.Current)+int64(additional) <= int64(u.Limit)
}

// Utilization — доля использования (QuotaCheckResponse.utilization). При
// нулевом пределе: 0, если ничего не занято, иначе 1 — ресурс исчерпан.
func (u Usage) Utilization() float64 {
	if u.Limit <= 0 {
		if u.Current > 0 {
			return 1
		}
		return 0
	}
	return float64(u.Current) / float64(u.Limit)
}

// NearLimit — достигнут порог предупреждения: занято не меньше
// WarningPercent процентов предела (FR-12). Ничего не занято — не
// предупреждение, в том числе при нулевом пределе. Сравнение — в целых
// числах: 8 из 10 — ровно 80 %, без погрешности деления.
func (u Usage) NearLimit() bool {
	return u.Current > 0 && int64(u.Current)*100 >= int64(u.Limit)*WarningPercent
}

// Exhausted — занято не меньше предела: добавить ещё нельзя.
func (u Usage) Exhausted() bool { return !u.Allows(1) }

// quotaNouns — ресурс в родительном падеже множественного числа: «предел
// пользователей».
var quotaNouns = map[QuotaResource]string{
	QuotaDevices: "устройств",
	QuotaUsers:   "пользователей",
	QuotaSites:   "площадок",
}

// QuotaDetail — пояснение отказа для клиента (apperr.Error.Detail): какой
// предел исчерпан и его значение (FR-11a, US-214). Для пользователей —
// что приглашения занимают места: иначе «3 из 3» при двух участниках
// непонятно.
func QuotaDetail(u Usage) string {
	noun, ok := quotaNouns[u.Resource]
	if !ok {
		noun = string(u.Resource)
	}
	d := fmt.Sprintf("Достигнут предел тарифа по числу %s: занято %d из %d.", noun, u.Current, u.Limit)
	if u.Resource == QuotaUsers {
		d += " Места занимают участники и действующие приглашения."
	}
	return d + " Чтобы добавить ещё, перейдите на тариф выше или освободите место."
}
