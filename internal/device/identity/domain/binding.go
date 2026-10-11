package domain

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Ошибки привязки.
var (
	// ErrClaimRejected — привязка по серийному номеру и коду отклонена.
	// ОДНА ошибка на все причины: устройства с таким номером нет, оно уже
	// привязано (к этой или другой организации), код неверен или погашен.
	// Серийный номер не секрет — он на корпусе и в накладной, — и
	// различимые ответы позволили бы перебором номеров узнать, какие
	// устройства существуют и какие свободны (FR-14, FR-51; C4 L4
	// 10f/06-claim-code-verifier.puml, indistinguishableError).
	ErrClaimRejected = errors.New("device: устройство с таким серийным номером и кодом привязки не найдено")
	// ErrInvalidRoom — подпись помещения длиннее MaxRoomLength либо с
	// управляющими символами.
	ErrInvalidRoom = errors.New("device: подпись помещения — до 100 символов без управляющих")
)

// MaxRoomLength — предел длины подписи помещения («кабинет 312»).
const MaxRoomLength = 100

// NormalizeRoom — подпись помещения без пробелов по краям; пустая —
// помещение не указано.
func NormalizeRoom(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxRoomLength {
		return "", ErrInvalidRoom
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return "", ErrInvalidRoom
		}
	}
	return s, nil
}

// Claim — непривязанное устройство, найденное по серийному номеру, и
// имитовставка его действующего кода привязки. CodeMAC == nil — кода нет:
// он погашен привязкой и ещё не перевыпущен.
type Claim struct {
	DeviceID uuid.UUID
	CodeMAC  []byte
}

// Binding — изменение строки устройства при привязке к организации
// (FR-14): организация, копия её статуса и срок хранения показаний по её
// тарифу (И-4, Р-7), подпись помещения, момент привязки. Номер привязки
// увеличивается на единицу в той же записи (06-data-contracts.md, раздел
// 3.6). Площадки нет: устройство после привязки нераспределено (FR-54),
// закрепление — отдельная операция (R1.3.5).
type Binding struct {
	DeviceID      uuid.UUID
	TenantID      uuid.UUID
	TenantStatus  TenantStatus
	RetentionDays int32
	Room          string
	BoundAt       time.Time
}

// NewBinding — привязка устройства deviceID к организации tenantID в
// статусе tenantStatus. Организация, не принимающая устройств
// (не подтверждена, ожидает оплаты, приостановлена, заблокирована), —
// ErrTenantNotOperational.
func NewBinding(deviceID, tenantID uuid.UUID, tenantStatus TenantStatus, retentionDays int32, room string, now time.Time) (Binding, error) {
	if !tenantStatus.AcceptsDevices() {
		return Binding{}, ErrTenantNotOperational
	}
	return Binding{
		DeviceID:      deviceID,
		TenantID:      tenantID,
		TenantStatus:  tenantStatus,
		RetentionDays: retentionDays,
		Room:          room,
		BoundAt:       now.UTC(),
	}, nil
}

// Unbound — устройство d после отвязки в момент at (FR-14b; 10f/08):
// организации, площадки, помещения, статуса организации и срока хранения
// нет, номер привязки увеличен.
func Unbound(d Device, at time.Time) Device {
	d.TenantID, d.SiteID, d.Room = uuid.Nil, uuid.Nil, ""
	d.TenantStatus, d.RetentionDays = "", 0
	d.Status = StatusUnbound
	d.BindingGeneration++
	d.UnboundAt = at.UTC()
	return d
}

// Blocked — устройство d после блокировки в момент at (R1.6.2): как
// после отвязки, но со статусом BLOCKED — привязать его заново и выпустить
// ему сертификат нельзя.
func Blocked(d Device, at time.Time) Device {
	d = Unbound(d, at)
	d.Status = StatusBlocked
	return d
}
