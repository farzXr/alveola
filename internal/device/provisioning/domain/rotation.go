package domain

import (
	"errors"
	"time"
)

// RotationWindow — за сколько до истечения сертификата устройство
// ротирует его (FR-17c, US-304; 10f/03, thresholdRule): с запасом на
// неделю без связи. Раньше окна ротация отклоняется: прошивка в цикле
// иначе выпускала бы сертификат при каждой перезагрузке.
const RotationWindow = 14 * 24 * time.Hour

// DefaultRotationOverlap — окно перекрытия по умолчанию (10f/03,
// overlapRule): столько прежний сертификат действует после выпуска нового,
// если устройство не подтвердило применение нового раньше. Трое суток —
// устройство, потерявшее ответ на ротацию и ушедшее в офлайн на выходные,
// повторит ротацию прежним сертификатом и получит тот же новый.
const DefaultRotationOverlap = 72 * time.Hour

// Отказы ротации (контракт rotateDeviceCertificate).
var (
	// ErrCurrentInvalid — сертификат соединения неизвестен реестру,
	// отозван или истёк (401). FR-17b: точка входа проверяет статус
	// отзыва по реестру, а не только цепочку TLS.
	ErrCurrentInvalid = errors.New("текущий сертификат неизвестен, отозван или истёк")
	// ErrRotationTooEarly — до истечения больше RotationWindow (409).
	ErrRotationTooEarly = errors.New("ротация раньше окна в 14 суток до истечения")
)

// CSRKeyReused — код отказа запроса на сертификат: ключ уже использовался
// устройством (FR-17c: «сертификат выпускается на новый ключ — иначе
// смысл ротации теряется»).
const CSRKeyReused = "key-reused"

// RotationPlan — решение о ротации (10f/03, rotationFlow).
type RotationPlan struct {
	// Current — сертификат соединения.
	Current Certificate
	// Existing — уже выпущенный на тот же ключ сертификат-замена:
	// вернуть его (повтор после потери ответа, idempotencyRule). nil —
	// выпустить новый.
	Existing *Certificate
	// Revoke — прежде выпущенная замена на другой ключ: отзывается сразу,
	// иначе устройство с похищенным ключом получило бы сертификат «про
	// запас» (idempotencyRule, оговорка).
	Revoke []Certificate
}

// DecideRotation применяет правила ротации по сертификату соединения
// currentSerial и хешу ключа запроса keyHash:
//
//   - сертификата нет у устройства, он отозван или истёк — ErrCurrentInvalid;
//   - устройство заблокировано — ErrDeviceBlocked;
//   - сертификат уже ожидает замещения и замена выпущена на тот же ключ —
//     вернуть замену; на другой ключ — замену отозвать и выпустить новую;
//   - сертификат ещё не в окне ротации — ErrRotationTooEarly;
//   - ключ уже был у любого сертификата устройства — CSRError
//     CSRKeyReused;
//   - иначе — выпустить.
func DecideRotation(d DeviceRecord, certs []Certificate, currentSerial, keyHash string, now time.Time) (RotationPlan, error) {
	var plan RotationPlan
	found := false
	for _, c := range certs {
		if c.SerialHex == currentSerial {
			plan.Current, found = c, true
		}
	}
	if !found || !plan.Current.Usable(now) {
		return RotationPlan{}, ErrCurrentInvalid
	}
	if d.Status == DeviceStatusBlocked {
		return RotationPlan{}, ErrDeviceBlocked
	}
	if plan.Current.State == StatePendingSupersede {
		for i := range certs {
			s := certs[i]
			if s.ID != plan.Current.SupersededBy || !s.Usable(now) {
				continue
			}
			if s.PublicKeyHash == keyHash {
				plan.Existing = &certs[i]
				return plan, nil
			}
			plan.Revoke = append(plan.Revoke, s)
		}
	} else if plan.Current.ExpiresAt.Sub(now) > RotationWindow {
		return RotationPlan{}, ErrRotationTooEarly
	}
	for _, c := range certs {
		if c.PublicKeyHash == keyHash {
			return RotationPlan{}, csrError(CSRKeyReused, "ключ запроса уже использовался устройством: ротация — только на новый ключ")
		}
	}
	return plan, nil
}

// Activates — подтверждение сертификата публикацией через брокер
// переводит его в ACTIVE (10f/00: Issued → Active): он выпущен, действует
// и ещё не подтверждён. Подтверждение заодно завершает окно перекрытия
// прежнего сертификата, который он замещает (10f/03, step5OwnerRule,
// досрочное завершение).
func (c Certificate) Activates(now time.Time) bool {
	return c.State == StateIssued && c.Usable(now)
}
