package domain

import (
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
)

// Выкат на партию пилота (R1.8.5; R1.0.3, разделы 4.6.1 и 4.8): правила,
// которые сервер OTA проверяет до того, как образ уйдёт на устройства.

// Отказы начала выката.
var (
	// ErrSignerNotBurned — образ подписан ключом, дайджеста которого нет
	// среди выжженных в eFuse устройств партии (SECURE_BOOT_DIGEST0/1):
	// загрузчик такой образ не примет, а устройство потратит попытку и
	// останется на прежнем выпуске.
	ErrSignerNotBurned = errors.New("ota: образ подписан ключом, не выжженным в устройствах партии")
	// ErrSecureVersionBelow — secure_version выпуска ниже уже выкаченного:
	// устройства, принявшие более поздний выпуск, подняли eFuse
	// SECURE_VERSION необратимо и такой образ не запустят.
	ErrSecureVersionBelow = errors.New("ota: secure_version выпуска ниже уже выкаченного — повышение необратимо")
	// ErrSecureVersionUnconfirmed — выпуск повышает secure_version, а
	// ответственный за выпуск этого явно не подтвердил.
	ErrSecureVersionUnconfirmed = errors.New("ota: выпуск повышает secure_version необратимо — нужно подтверждение")
	// ErrKeyDigests — файл дайджестов ключей не разбирается.
	ErrKeyDigests = errors.New("ota: дайджесты ключей — по строке из 64 шестнадцатеричных знаков")
)

// NoFailureLimit — «абсолютного порога отказов нет»: выкат на партию
// останавливается только по доле (MaxFailurePercent). Наибольшее значение
// колонки, а не NULL: max_failures остаётся NOT NULL ради версии R1.2.1
// (миграция 1080501).
const NoFailureLimit = math.MaxInt32

// FactorySecureVersion — secure_version заводской прошивки партии
// (CONFIG_BOOTLOADER_APP_SECURE_VERSION=1 в sdkconfig.defaults.release,
// R1.0.3): до первого выката столько прожжено в eFuse каждого устройства.
const FactorySecureVersion = 1

// KeyDigest — дайджест открытого ключа Secure Boot v2 так, как его
// считает espsecure.py digest_sbv2_public_key и как он прожигается в eFuse
// (SECURE_BOOT_DIGESTn; R1.0.3, раздел 4.5, digests.txt): SHA-256 части
// блока подписи с ключом — модуль N, экспонента E, R⁻¹ = 2^(2·3072) mod N
// и M′ = −N⁻¹ mod 2^32, все числа младшим байтом вперёд. Тот же дайджест
// возвращает VerifySignature для ключа, подписавшего образ.
func KeyDigest(pub *rsa.PublicKey) (string, error) {
	if pub == nil || pub.N.BitLen() != rsaBytes*8 {
		return "", errors.New("ota: ожидается открытый ключ RSA-3072")
	}
	rinv := new(big.Int).Lsh(big.NewInt(1), uint(2*rsaBytes*8))
	rinv.Mod(rinv, pub.N)
	word := new(big.Int).Lsh(big.NewInt(1), 32)
	inv := new(big.Int).ModInverse(new(big.Int).Mod(pub.N, word), word)
	if inv == nil {
		return "", errors.New("ota: модуль ключа чётный")
	}
	mdash := new(big.Int).Sub(word, inv)
	mdash.Mod(mdash, word)
	blob := make([]byte, 0, 2*rsaBytes+8)
	blob = append(blob, reversed(pub.N.FillBytes(make([]byte, rsaBytes)))...)
	blob = binary.LittleEndian.AppendUint32(blob, uint32(pub.E)) // #nosec G115 -- экспонента RSA — 65537
	blob = append(blob, reversed(rinv.FillBytes(make([]byte, rsaBytes)))...)
	blob = binary.LittleEndian.AppendUint32(blob, uint32(mdash.Uint64())) // #nosec G115 -- M′ < 2^32 по построению
	sum := sha256.Sum256(blob)
	return hex.EncodeToString(sum[:]), nil
}

// ParseKeyDigests — дайджесты из файла digests.txt выпуска (R1.0.3,
// раздел 4.5: строка на ключ, hex) либо перечня через запятую. Регистр и
// пробелы не важны; пустые строки пропускаются; дубли убираются.
func ParseKeyDigests(s string) ([]string, error) {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		d := strings.ToLower(strings.Join(strings.Fields(f), ""))
		if d == "" {
			continue
		}
		if b, err := hex.DecodeString(d); err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("%w: %q", ErrKeyDigests, f)
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: ни одного дайджеста", ErrKeyDigests)
	}
	return out, nil
}

// CheckSigner — ключ подписи выпуска выжжен в устройствах партии
// (дайджесты burned — digests.txt её выпуска подготовки, R1.0.3, раздел
// 4.4, шаг журнала партии).
func CheckSigner(r Release, burned []string) error {
	if slices.Contains(burned, r.SignerKeyDigest) {
		return nil
	}
	return fmt.Errorf("%w: подписан ключом %s, выжжены %s", ErrSignerNotBurned, r.SignerKeyDigest,
		strings.Join(burned, ", "))
}

// CheckSecureVersion — правила secure_version при начале выката (R1.0.3,
// раздел 4.6.1). baseline — наибольший secure_version выпусков, которые
// уже выкатывались (выката не было — FactorySecureVersion): столько, не
// меньше, прожжено в eFuse устройств, принявших выпуск. Выпуск ниже —
// отказ: устройства его не запустят. Выпуск выше повышает eFuse
// необратимо (не больше MaxSecureVersion раз за срок службы) —
// допускается, только если confirm равен его secure_version: ответственный
// за выпуск называет число, а не ставит флажок.
func CheckSecureVersion(r Release, baseline, confirm int) error {
	switch {
	case r.SecureVersion < baseline:
		return fmt.Errorf("%w: %d у выпуска %s, выкачено %d", ErrSecureVersionBelow, r.SecureVersion, r.Version, baseline)
	case r.SecureVersion > baseline && confirm != r.SecureVersion:
		return fmt.Errorf("%w: выпуск %s поднимает secure_version с %d до %d — повторите с подтверждением %d",
			ErrSecureVersionUnconfirmed, r.Version, baseline, r.SecureVersion, r.SecureVersion)
	}
	return nil
}

// ShouldPause — пора ли остановить выкат по отказам (R1.8.5): число
// отказов достигло абсолютного порога MaxFailures либо их доля среди
// устройств, завершивших обновление (успех или отказ, учитываемый в
// порог), превысила MaxFailurePercent (0 — порог доли не задан). Доля —
// строго выше порога: 1 отказ при 3 успехах (25 %) при пороге 25 % выкат
// не останавливает, 2 отказа при 2 успехах — останавливают. Доля — по
// завершившим, а не по группе: отказ раньше первого успеха — это 100 %, и
// выкат останавливается сразу, а не после того, как испорченный образ
// получит четверть партии.
func (r Rollout) ShouldPause(failures, succeeded int) bool {
	if failures == 0 {
		return false
	}
	if r.MaxFailures > 0 && r.MaxFailures != NoFailureLimit && failures >= r.MaxFailures {
		return true
	}
	finished := failures + succeeded
	return r.MaxFailurePercent > 0 && failures*100 > r.MaxFailurePercent*finished
}
