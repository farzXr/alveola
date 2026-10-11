package domain

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Ошибки кода привязки и загрузки партии.
var (
	// ErrInvalidClaimCode — строка не является кодом привязки: не та
	// длина или символ вне алфавита.
	ErrInvalidClaimCode = errors.New("device: код привязки — 10 символов алфавита Crockford base32")
	// ErrDuplicateDevice — устройство с таким идентификатором уже есть.
	ErrDuplicateDevice = errors.New("device: идентификатор устройства уже зарегистрирован")
)

// ClaimCodeLength — символов в коде привязки. FR-14b: энтропия не менее
// 50 бит — 10 символов base32 по 5 бит; шестизначный код (10⁶ значений)
// обращается перебором при утечке копии базы даже с ограничением попыток.
const ClaimCodeLength = 10

// claimAlphabet — алфавит Crockford base32: 32 символа без I, L, O и U.
// Код печатается на корпусе и вводится человеком, а в этом алфавите нет
// пар, которые путают при чтении (O и 0, I и 1, L и 1); ParseClaimCode
// принимает спорные символы и приводит их к каноническим.
const claimAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ClaimCode — код привязки в каноническом виде: 10 символов claimAlphabet
// без разделителей. Открытый код существует только на корпусе устройства
// и в ответе операции, которая его выпустила (загрузка партии, отвязка,
// перевыпуск); в базе — лишь его имитовставка (FR-14b, C4 L4
// 10f/06-claim-code-verifier.puml).
type ClaimCode string

// GenerateClaimCode выпускает новый код из источника случайности random
// (crypto/rand.Reader). Каждый байт даёт один символ: 256 делится на 32,
// поэтому символы распределены равномерно, и 10 символов — ровно 50 бит.
func GenerateClaimCode(random io.Reader) (ClaimCode, error) {
	var b [ClaimCodeLength]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return "", fmt.Errorf("device: случайные байты кода привязки: %w", err)
	}
	out := make([]byte, ClaimCodeLength)
	for i, v := range b {
		out[i] = claimAlphabet[v&31]
	}
	return ClaimCode(out), nil
}

// ParseClaimCode приводит введённый человеком код к каноническому виду:
// регистр не важен, пробелы и дефисы (группы на корпусе — «ABCDE-FGHJK»)
// отбрасываются, O читается как 0, I и L — как 1 (правило Crockford).
func ParseClaimCode(s string) (ClaimCode, error) {
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToUpper(r)
		switch {
		case r == '-' || unicode.IsSpace(r):
			continue
		case r == 'O':
			r = '0'
		case r == 'I' || r == 'L':
			r = '1'
		}
		if r > unicode.MaxASCII || !strings.ContainsRune(claimAlphabet, r) {
			return "", ErrInvalidClaimCode
		}
		b.WriteRune(r)
		if b.Len() > ClaimCodeLength {
			return "", ErrInvalidClaimCode
		}
	}
	if b.Len() != ClaimCodeLength {
		return "", ErrInvalidClaimCode
	}
	return ClaimCode(b.String()), nil
}

// Display — код для печати и показа человеку: две группы по пять
// символов через дефис.
func (c ClaimCode) Display() string {
	if len(c) != ClaimCodeLength {
		return string(c)
	}
	return string(c[:5]) + "-" + string(c[5:])
}

// claimMessagePrefix — метка области имитовставки кода привязки: та же
// функция с тем же ключом для другого секрета дала бы несравнимое
// значение.
const claimMessagePrefix = "alveola.claim-code.v1\x00"

// ClaimMessage — сообщение, имитовставка которого хранится в
// devices.device_claims.claim_code_hmac: метка области, идентификатор
// устройства и код. Устройство входит в сообщение, поэтому имитовставку
// кода одного устройства нельзя перенести в строку другого.
func ClaimMessage(deviceID uuid.UUID, code ClaimCode) []byte {
	msg := make([]byte, 0, len(claimMessagePrefix)+len(deviceID)+len(code))
	msg = append(msg, claimMessagePrefix...)
	msg = append(msg, deviceID[:]...)
	return append(msg, code...)
}

// MaxSerialLength — предел длины серийного номера партии.
const MaxSerialLength = 64

// NormalizeSerial — серийный номер устройства партии: без пробелов по
// краям, непустой, не длиннее MaxSerialLength, без пробельных и
// управляющих символов внутри (номер печатается на корпусе и вводится
// при привязке — пробел внутри невидим и неотличим от его отсутствия).
func NormalizeSerial(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > MaxSerialLength {
		return "", ErrInvalidSerial
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError {
			return "", ErrInvalidSerial
		}
	}
	return s, nil
}

// NewProvisionedDevice — устройство партии: занесено в реестр, кода
// привязки ждёт, организации нет (tenant_id IS NULL; 06-data-contracts.md,
// раздел 2.1). Номер привязки — 0: привязок ещё не было.
func NewProvisionedDevice(id uuid.UUID, serial string, now time.Time) (Device, error) {
	serial, err := NormalizeSerial(serial)
	if err != nil {
		return Device{}, err
	}
	return Device{
		ID:                            id,
		Serial:                        serial,
		Status:                        StatusProvisioned,
		RequestedTelemetryIntervalSec: DefaultTelemetryIntervalSec,
		ProvisionedAt:                 now.UTC(),
	}, nil
}
