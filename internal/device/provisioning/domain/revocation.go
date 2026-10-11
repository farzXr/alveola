package domain

import (
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"time"
)

// Valid — причина из перечня контракта (RevocationReason без
// UNSPECIFIED).
func (r RevocationReason) Valid() bool {
	switch r {
	case ReasonUnbound, ReasonRebound, ReasonCompromised, ReasonSuperseded,
		ReasonTenantDeleted, ReasonLost, ReasonDecommissioned:
		return true
	default:
		return false
	}
}

// TerminatesSession — отзыв с этой причиной сопровождается запретом
// идентификатора клиента на брокере и разрывом активной сессии (10f/04,
// revocationSequence, шаги 3 и 4). Единственное исключение — SUPERSEDED
// (supersededException): при плановой ротации сессия уже установлена по
// новому сертификату, и разрыв дал бы потерю связи у каждого устройства
// раз в 90 дней.
func (r RevocationReason) TerminatesSession() bool { return r != ReasonSuperseded }

// Announced — отзыв с этой причиной публикуется событием
// device.certificate.revoked (R1.6.2): организация отзывает сертификат
// своего устройства, не отвязывая его (скомпрометирован, утерян, выведен
// из эксплуатации), и Device Runtime переводит устройство в OFFLINE с
// причиной CERTIFICATE_REVOKED — открытые тревоги закрываются (FR-22e).
// Отзыв при отвязке, перепривязке и удалении организации сам вызван
// событием смены привязки (оно и закрывает тревоги), а плановая ротация
// (SUPERSEDED) не порождает ни события, ни тревоги (TC-FR17c-02).
func (r RevocationReason) Announced() bool {
	switch r {
	case ReasonCompromised, ReasonLost, ReasonDecommissioned:
		return true
	case ReasonUnbound, ReasonRebound, ReasonSuperseded, ReasonTenantDeleted:
		return false
	default:
		return false
	}
}

// ErrDeviceNotInTenant — устройство не принадлежит организации, от имени
// которой запрошен отзыв (для вызывающего — «не найдено», FR-51).
var ErrDeviceNotInTenant = errors.New("устройство не принадлежит организации")

// ErrUnknownCertificate — сертификата с этим серийным номером у устройства
// нет.
var ErrUnknownCertificate = errors.New("сертификат не найден у устройства")

// RevocationTargets — сертификаты устройства, которые отзываются: все
// действующие (serialHex пуст: «отозвать всё», RevokeInput 10f/04) либо
// один — с серийным номером serialHex. Уже отозванный или истёкший в цели
// не входит: повторный отзыв — не ошибка, а пустой набор (отзыв выполняется
// «хотя бы раз», 10f/08, outboxForRevocationRule). Серийного номера нет у
// устройства вовсе — ErrUnknownCertificate.
func RevocationTargets(certs []Certificate, serialHex string, now time.Time) ([]Certificate, error) {
	var out []Certificate
	found := serialHex == ""
	for _, c := range certs {
		if serialHex != "" && c.SerialHex != serialHex {
			continue
		}
		found = true
		if c.Usable(now) {
			out = append(out, c)
		}
	}
	if !found {
		return nil, ErrUnknownCertificate
	}
	return out, nil
}

// CRL — список отзыва центра устройств (10f/05, CRLArtifact): DER в том
// виде, в каком его подписал центр, и поля, по которым публикатор решает,
// новее ли он сохранённого.
type CRL struct {
	DER []byte
	// Number — номер списка (расширение cRLNumber, RFC 5280, раздел
	// 5.2.3): центр увеличивает его при каждом выпуске.
	Number     *big.Int
	ThisUpdate time.Time
	// NextUpdate — до какого момента брокер считает список актуальным:
	// после него список недействителен, и брокер отказывает всем
	// подключениям.
	NextUpdate time.Time
	// FetchedAt — когда список получен от центра: по нему считается
	// возраст публикации (alveola_device_crl_age_seconds).
	FetchedAt time.Time
	// Revoked — число отозванных сертификатов в списке.
	Revoked int
}

// ErrCRLInvalid — ответ центра не является списком отзыва.
var ErrCRLInvalid = errors.New("список отзыва не разбирается")

// ParseCRL разбирает список отзыва в DER. Подпись не проверяется: список
// получен от центра по TLS с проверкой корнем устройств, а брокер
// проверяет подпись сам при каждом использовании списка.
func ParseCRL(der []byte, fetchedAt time.Time) (CRL, error) {
	l, err := x509.ParseRevocationList(der)
	if err != nil {
		return CRL{}, fmt.Errorf("%w: %w", ErrCRLInvalid, err)
	}
	if l.Number == nil {
		return CRL{}, fmt.Errorf("%w: нет номера списка", ErrCRLInvalid)
	}
	return CRL{
		DER:        der,
		Number:     l.Number,
		ThisUpdate: l.ThisUpdate.UTC(),
		NextUpdate: l.NextUpdate.UTC(),
		FetchedAt:  fetchedAt.UTC(),
		Revoked:    len(l.RevokedCertificateEntries),
	}, nil
}

// Contains — сертификат с серийным номером serial в списке.
func (c CRL) Contains(serial *big.Int) bool {
	l, err := x509.ParseRevocationList(c.DER)
	if err != nil {
		return false
	}
	for _, e := range l.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(serial) == 0 {
			return true
		}
	}
	return false
}

// NewerThan — список новее other: номер больше. Равный номер — тот же
// список (повторное получение), он «не новее».
func (c CRL) NewerThan(other CRL) bool {
	return other.Number == nil || c.Number.Cmp(other.Number) > 0
}
