package domain

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"math/big"
	"strconv"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// Обновление прошивки по воздуху (FR-19b, US-307; решение ОВ-10, R1.0.3,
// разделы 4.5 и 4.6). Образ выпуска — app-signed.bin: образ приложения
// ESP-IDF с сектором подписи Secure Boot v2 в конце. Сервер OTA проверяет
// подпись при публикации (первая из трёх проверок R1.0.3, раздел 4.6.1;
// вторая — прошивка при записи образа, третья — загрузчик при каждом
// запуске), а версию и secure_version берёт из самого образа
// (esp_app_desc_t), а не из слов публикующего: иначе выпуск с
// заниженной версией в метаданных обошёл бы запрет понижения.

// ProjectName — имя проекта ESP-IDF прошивки устройства
// (firmware/alveola-device/CMakeLists.txt, project()): образ другого
// проекта сервер не публикует.
const ProjectName = "alveola-device"

// ChipESP32S3 — идентификатор чипа в заголовке образа (esp_chip_id_t,
// ESP_CHIP_ID_ESP32S3): модуль устройств пилота (R0.0.6).
const ChipESP32S3 = 9

// MaxSecureVersion — наибольший secure_version: поле eFuse — 16 бит,
// счётчик — число прожжённых битов (CONFIG_BOOTLOADER_APP_SEC_VER_SIZE_EFUSE_FIELD=16;
// R1.0.3, раздел 4.6.1).
const MaxSecureVersion = 16

// MaxImageSize — предел образа: прикладная партиция — 3 МБ
// (partitions.csv, R1.0.3, раздел 4.3).
const MaxImageSize = 3 << 20

// Формат сектора подписи Secure Boot v2 (espsecure.py sign_data
// --version 2; ESP-IDF, «Signature Block Format»): данные образа
// дополнены байтами 0xFF до кратного 4096, за ними — сектор 4096 байт с
// одним–тремя блоками по 1216 байт.
const (
	sectorSize     = 4096
	sigBlockSize   = 1216
	sigBlockCRCLen = 1196
	sigBlockMax    = 3
	sigBlockMagic  = 0xE7
	sigVersionRSA  = 0x02
	rsaBytes       = 384 // RSA-3072
	// Блок: магия, версия, 2 байта выравнивания, SHA-256 данных (32),
	// модуль n (384, младшим байтом вперёд), экспонента e (4), rinv (384),
	// m' (4), подпись (384, младшим байтом вперёд), CRC32 первых 1196
	// байт, 16 байт дополнения.
	offDigest = 4
	offN      = offDigest + 32
	offE      = offN + rsaBytes
	offRinv   = offE + 4
	offM      = offRinv + rsaBytes
	offSig    = offM + 4
	offCRC    = offSig + rsaBytes
)

// Заголовок образа ESP-IDF (esp_image_header_t, 24 байта) и описание
// приложения esp_app_desc_t в начале первого сегмента (после заголовка
// сегмента, 8 байт).
const (
	imageMagic   = 0xE9
	appDescMagic = 0xABCD5432
	offChipID    = 12
	appDescAt    = 24 + 8
	appDescSize  = 256
)

// Отказы публикации образа (alveola firmware publish).
var (
	// ErrImageFormat — файл не образ приложения ESP-IDF для ESP32-S3 либо
	// без описания приложения.
	ErrImageFormat = errors.New("образ не является образом приложения ESP-IDF для ESP32-S3")
	// ErrImageUnsigned — нет ни одного целого блока подписи Secure Boot v2
	// RSA-3072.
	ErrImageUnsigned = errors.New("образ без блока подписи Secure Boot v2 (RSA-3072)")
	// ErrSignatureInvalid — подпись блока не сходится с данными образа.
	ErrSignatureInvalid = errors.New("подпись образа неверна")
	// ErrSignerUntrusted — подпись верна, но ключ не из доверенных
	// (sb-pub-0.pem, sb-pub-1.pem): такой образ загрузчик устройства не
	// запустит.
	ErrSignerUntrusted = errors.New("образ подписан ключом, которому устройства не доверяют")
	// ErrVersionFormat — версия образа не вида MAJOR.MINOR.PATCH.
	ErrVersionFormat = errors.New("версия образа не вида MAJOR.MINOR.PATCH")
	// ErrDowngrade — версия не выше уже опубликованных либо secure_version
	// ниже наибольшего опубликованного (FR-19b: защита от установки более
	// ранней версии).
	ErrDowngrade = errors.New("версия образа не выше опубликованной")
)

// Version — версия прошивки MAJOR.MINOR.PATCH (PROJECT_VER образа;
// R1.0.3, раздел 4.6.1: обычный выпуск различается версией приложения).
type Version struct {
	Major, Minor, Patch int
}

// ParseVersion разбирает строгую версию MAJOR.MINOR.PATCH (без префикса
// «v» и суффиксов): сравнение версий — основа запрета понижения, и
// «0.3.0-rc1» с неочевидным порядком здесь недопустим.
func ParseVersion(s string) (Version, error) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Version{}, ErrVersionFormat
	}
	var n [3]int
	for i, p := range parts {
		if p == "" || len(p) > 6 || (len(p) > 1 && p[0] == '0') {
			return Version{}, ErrVersionFormat
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return Version{}, ErrVersionFormat
		}
		n[i] = v
	}
	return Version{Major: n[0], Minor: n[1], Patch: n[2]}, nil
}

// String — MAJOR.MINOR.PATCH.
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// Compare — -1, 0, 1: v меньше, равна, больше w.
func (v Version) Compare(w Version) int {
	for _, d := range [3]int{v.Major - w.Major, v.Minor - w.Minor, v.Patch - w.Patch} {
		switch {
		case d < 0:
			return -1
		case d > 0:
			return 1
		}
	}
	return 0
}

// ImageInfo — сведения образа выпуска: из заголовка, описания приложения
// и блока подписи.
type ImageInfo struct {
	Version       Version
	SecureVersion int
	ProjectName   string
	IDFVersion    string
	// SHA256 — SHA-256 файла целиком (шестнадцатеричный): устройство
	// сверяет с ним скачанное до записи (поле sha256 предложения).
	SHA256 string
	Size   int
	// SignerKeyDigest — SHA-256 открытого ключа подписи в формате блока
	// (то же значение, что digests.txt выпуска и eFuse SECURE_BOOT_DIGESTn;
	// R1.0.3, раздел 4.5.1).
	SignerKeyDigest string
}

// InspectImage разбирает и проверяет образ выпуска: формат образа
// ESP-IDF для ESP32-S3, описание приложения с именем проекта
// ProjectName, версию MAJOR.MINOR.PATCH, secure_version не больше
// MaxSecureVersion и подпись Secure Boot v2 одним из ключей trusted.
func InspectImage(img []byte, trusted []*rsa.PublicKey) (ImageInfo, error) {
	if len(img) > MaxImageSize {
		return ImageInfo{}, fmt.Errorf("%w: размер %d больше партиции (%d)", ErrImageFormat, len(img), MaxImageSize)
	}
	info, err := parseAppDesc(img)
	if err != nil {
		return ImageInfo{}, err
	}
	digest, err := VerifySignature(img, trusted)
	if err != nil {
		return ImageInfo{}, err
	}
	info.SignerKeyDigest = digest
	sum := sha256.Sum256(img)
	info.SHA256 = hex.EncodeToString(sum[:])
	info.Size = len(img)
	return info, nil
}

// AppDescription — описание приложения образа без проверки подписи: что
// читает прошивка из начала скачиваемого образа до записи (версия и
// secure_version против предложения и eFuse; R1.8.5 — эмуляция устройства
// в test/devicesim).
func AppDescription(img []byte) (ImageInfo, error) { return parseAppDesc(img) }

// parseAppDesc — заголовок образа и описание приложения (esp_app_desc_t:
// magic_word, secure_version, reserv1[2], version[32], project_name[32],
// time[16], date[16], idf_ver[32], …).
func parseAppDesc(img []byte) (ImageInfo, error) {
	if len(img) < appDescAt+appDescSize || img[0] != imageMagic || img[1] == 0 {
		return ImageInfo{}, ErrImageFormat
	}
	if chip := binary.LittleEndian.Uint16(img[offChipID:]); chip != ChipESP32S3 {
		return ImageInfo{}, fmt.Errorf("%w: идентификатор чипа %d", ErrImageFormat, chip)
	}
	d := img[appDescAt : appDescAt+appDescSize]
	if binary.LittleEndian.Uint32(d[0:]) != appDescMagic {
		return ImageInfo{}, fmt.Errorf("%w: нет описания приложения", ErrImageFormat)
	}
	sv := binary.LittleEndian.Uint32(d[4:])
	if sv > MaxSecureVersion {
		return ImageInfo{}, fmt.Errorf("%w: secure_version %d больше %d", ErrImageFormat, sv, MaxSecureVersion)
	}
	project := cstring(d[48:80])
	if project != ProjectName {
		return ImageInfo{}, fmt.Errorf("%w: проект %q, ожидается %q", ErrImageFormat, project, ProjectName)
	}
	v, err := ParseVersion(cstring(d[16:48]))
	if err != nil {
		return ImageInfo{}, err
	}
	return ImageInfo{Version: v, SecureVersion: int(sv), ProjectName: project, IDFVersion: cstring(d[112:144])}, nil
}

// cstring — строка C из поля фиксированной длины; непечатаемые символы
// отбрасываются (значение попадает в журналы).
func cstring(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, string(b))
}

// VerifySignature проверяет сектор подписи Secure Boot v2 так же, как
// espsecure.py verify_signature --version 2: SHA-256 данных до сектора,
// CRC блока, подпись RSA-PSS (SHA-256, соль 32 байта) над хешем.
// Образ принимается, если хотя бы один целый блок подписан ключом из
// trusted; возвращается дайджест этого ключа. Ключ сравнивается с
// доверенными по модулю и экспоненте: открытый ключ блока — лишь
// заявление подписавшего.
func VerifySignature(img []byte, trusted []*rsa.PublicKey) (string, error) {
	return verifySignature(img, func(pub *rsa.PublicKey, _ string) bool {
		for _, k := range trusted {
			if k != nil && k.E == pub.E && k.N.Cmp(pub.N) == 0 {
				return true
			}
		}
		return false
	})
}

// VerifyBurned — та же проверка так, как её выполняет загрузчик устройства
// с Secure Boot v2 (R1.8.5; эмуляция устройства партии — test/devicesim):
// ключ блока принимается, если его дайджест прожжён в eFuse
// (SECURE_BOOT_DIGESTn, burned — digests.txt партии). Возвращается
// дайджест ключа подписавшего блока.
func VerifyBurned(img []byte, burned []string) (string, error) {
	return verifySignature(img, func(_ *rsa.PublicKey, digest string) bool {
		for _, d := range burned {
			if d == digest {
				return true
			}
		}
		return false
	})
}

// verifySignature — проверка сектора подписи с правилом доверия к ключу
// блока accept (ключ и его дайджест).
func verifySignature(img []byte, accept func(pub *rsa.PublicKey, digest string) bool) (string, error) {
	if len(img) < 2*sectorSize || len(img)%sectorSize != 0 {
		return "", fmt.Errorf("%w: размер не кратен 4096", ErrImageUnsigned)
	}
	data := img[:len(img)-sectorSize]
	sector := img[len(img)-sectorSize:]
	digest := sha256.Sum256(data)
	var invalid, untrusted bool
	for i := range sigBlockMax {
		blk := sector[i*sigBlockSize : (i+1)*sigBlockSize]
		if blk[0] != sigBlockMagic || blk[1] != sigVersionRSA ||
			crc32.ChecksumIEEE(blk[:sigBlockCRCLen]) != binary.LittleEndian.Uint32(blk[offCRC:]) {
			// Пустой слот (0xFF) либо повреждённый блок — как у espsecure,
			// пропускается.
			continue
		}
		if !bytes.Equal(blk[offDigest:offDigest+32], digest[:]) {
			invalid = true
			continue
		}
		pub := &rsa.PublicKey{
			N: new(big.Int).SetBytes(reversed(blk[offN : offN+rsaBytes])),
			E: int(binary.LittleEndian.Uint32(blk[offE:])),
		}
		sig := reversed(blk[offSig : offSig+rsaBytes])
		if rsa.VerifyPSS(pub, crypto.SHA256, digest[:], sig, &rsa.PSSOptions{SaltLength: 32, Hash: crypto.SHA256}) != nil {
			invalid = true
			continue
		}
		keyDigest := sha256.Sum256(blk[offN:offSig])
		if d := hex.EncodeToString(keyDigest[:]); accept(pub, d) {
			return d, nil
		}
		untrusted = true
	}
	switch {
	case untrusted:
		return "", ErrSignerUntrusted
	case invalid:
		return "", ErrSignatureInvalid
	}
	return "", ErrImageUnsigned
}

// reversed — копия b в обратном порядке байтов (числа блока записаны
// младшим байтом вперёд для периферии RSA).
func reversed(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[len(b)-1-i] = c
	}
	return out
}

// RolloutState — состояние выката (devices.firmware_rollouts.state).
type RolloutState string

// Состояния выката. Активен не больше одного выката в состоянии RUNNING
// или PAUSED: два одновременных выката разных версий предлагали бы
// устройству то одну, то другую.
const (
	// RolloutRunning — устройства группы получают предложение.
	RolloutRunning RolloutState = "RUNNING"
	// RolloutPaused — предложения не выдаются: остановлен вручную либо
	// автоматически по порогу отказов (PauseReason).
	RolloutPaused RolloutState = "PAUSED"
	// RolloutCompleted — завершён: дальше устройства этой версии не
	// получают (её получат при следующем выкате более новой версии).
	RolloutCompleted RolloutState = "COMPLETED"
	// RolloutCancelled — отменён.
	RolloutCancelled RolloutState = "CANCELLED"
)

// PauseReason — почему выкат остановлен.
type PauseReason string

// Причины остановки выката.
const (
	PauseManual PauseReason = "MANUAL"
	// PauseFailureThreshold — отказов (откат образа, исчерпанные попытки
	// загрузки) не меньше MaxFailures выката: остальным устройствам образ
	// не предлагается, пока ответственный за выпуск не разберётся
	// (R1.0.3, раздел 4.8: выкат группами — сначала образец, затем группа
	// OTA, затем остальные).
	PauseFailureThreshold PauseReason = "FAILURE_THRESHOLD"
)

// UpdateState — состояние обновления устройства в выкате
// (devices.device_firmware.state).
type UpdateState string

// Состояния обновления устройства.
const (
	// UpdateOffered — предложение выдано; устройство скачивает и ставит
	// образ.
	UpdateOffered UpdateState = "OFFERED"
	// UpdateSucceeded — устройство работает на новой версии и подтвердило
	// образ (esp_ota_mark_app_valid_cancel_rollback после подключения к
	// брокеру), либо сообщило новую версию при проверке.
	UpdateSucceeded UpdateState = "SUCCEEDED"
	// UpdateFailed — загрузка или проверка образа не удалась; устройство
	// осталось на прежней версии. Повторяется до MaxAttempts предложений.
	UpdateFailed UpdateState = "FAILED"
	// UpdateRolledBack — новый образ не подтвердил себя, загрузчик
	// вернул прежний: повторно этот образ устройству не предлагается.
	UpdateRolledBack UpdateState = "ROLLED_BACK"
)

// Outcome — результат обновления в отчёте устройства
// (FirmwareUpdateReport.outcome контракта без перевода регистра).
type Outcome string

// Результаты обновления.
const (
	OutcomeSucceeded  Outcome = "SUCCEEDED"
	OutcomeFailed     Outcome = "FAILED"
	OutcomeRolledBack Outcome = "ROLLED_BACK"
)

// DefaultMaxAttempts — сколько раз устройству предлагается образ после
// неудачной загрузки (firmware.max_attempts).
const DefaultMaxAttempts = 3

// Release — опубликованный выпуск (devices.firmware_releases).
type Release struct {
	ID              uuid.UUID
	Version         Version
	SecureVersion   int
	SHA256          string
	Size            int
	ObjectKey       string
	SignerKeyDigest string
	IDFVersion      string
}

// Rollout — выкат выпуска (devices.firmware_rollouts).
type Rollout struct {
	ID        uuid.UUID
	ReleaseID uuid.UUID
	State     RolloutState
	// Percent — доля парка (0–100) по корзине устройства; устройства
	// явной группы (Devices) получают предложение при любой доле.
	Percent int
	// MaxFailures — абсолютный порог остановки по отказам; NoFailureLimit
	// — не задан (только доля, R1.8.5).
	MaxFailures int
	// MaxFailurePercent — порог доли отказов среди завершивших обновление,
	// 1–100; 0 — не задан (R1.8.5, ShouldPause).
	MaxFailurePercent int
	PauseReason       PauseReason
}

// DeviceUpdate — состояние обновления устройства (devices.device_firmware).
// Пустой RolloutID — устройство ещё не участвовало ни в одном выкате.
type DeviceUpdate struct {
	DeviceID  uuid.UUID
	RolloutID uuid.UUID
	State     UpdateState
	Attempts  int
	LastError string
}

// Bucket — корзина устройства в выкате: 0–99, равномерно и устойчиво по
// паре «выкат, устройство». Устойчивость нужна, чтобы повышение доли с 10
// до 25 % добавляло устройства, а не меняло состав группы; зависимость от
// выката — чтобы первыми не оказывались одни и те же устройства в каждом
// выпуске.
func Bucket(rolloutID, deviceID uuid.UUID) int {
	h := sha256.New()
	h.Write(rolloutID[:])
	h.Write(deviceID[:])
	return int(binary.BigEndian.Uint32(h.Sum(nil)[:4]) % 100)
}

// Eligible — входит ли устройство в группу выката: явная группа либо
// корзина ниже доли.
func (r Rollout) Eligible(deviceID uuid.UUID, inGroup bool) bool {
	return inGroup || Bucket(r.ID, deviceID) < r.Percent
}

// OfferDecision — что ответить на проверку обновления.
type OfferDecision int

// Решения проверки обновления.
const (
	// OfferNone — обновления нет.
	OfferNone OfferDecision = iota
	// OfferNew — предложить образ и начать (или продолжить) попытку.
	OfferNew
	// OfferRepeat — предложение уже выдано и не исполнено (устройство
	// перезагрузилось до загрузки): повторить без новой попытки.
	OfferRepeat
	// OfferDone — устройство уже работает на версии выката: отметить
	// успех, предложения нет.
	OfferDone
)

// DecideOffer — решение по проверке обновления устройством, сообщившим
// версию current (FR-19b, US-307):
//
//   - устройство уже на версии выпуска — успех без предложения (отчёт
//     устройства мог потеряться);
//   - версия выпуска не выше текущей — ничего: сервер никогда не
//     предлагает понижение (вторая линия после запрета публикации,
//     третья — anti-rollback загрузчика);
//   - откат образа на этом устройстве — больше не предлагать;
//   - исчерпанные попытки загрузки — больше не предлагать;
//   - иначе — предложение (первое или повторное).
func DecideOffer(release Release, current Version, prev DeviceUpdate, rolloutID uuid.UUID, maxAttempts int) OfferDecision {
	switch c := release.Version.Compare(current); {
	case c == 0:
		if prev.RolloutID == rolloutID && prev.State == UpdateSucceeded {
			return OfferNone
		}
		return OfferDone
	case c < 0:
		return OfferNone
	}
	if prev.RolloutID != rolloutID {
		return OfferNew
	}
	switch prev.State {
	case UpdateOffered:
		return OfferRepeat
	case UpdateFailed:
		if prev.Attempts < maxAttempts {
			return OfferNew
		}
	case UpdateSucceeded, UpdateRolledBack:
	}
	return OfferNone
}

// FinalFailure — отказ, который считается в порог остановки выката:
// откат образа всегда, неудачная загрузка — когда попытки исчерпаны.
func FinalFailure(u DeviceUpdate, maxAttempts int) bool {
	return u.State == UpdateRolledBack || (u.State == UpdateFailed && u.Attempts >= maxAttempts)
}

// CheckDowngrade — запрет понижения при публикации (FR-19b; R1.0.3,
// раздел 4.6.1): версия нового образа выше каждой опубликованной, а
// secure_version не ниже наибольшего опубликованного — образ с меньшим
// secure_version не запустит ни одно устройство, получившее более
// поздний выпуск.
func CheckDowngrade(info ImageInfo, published []Release) error {
	for _, r := range published {
		if info.Version.Compare(r.Version) <= 0 {
			return fmt.Errorf("%w: %s не выше %s", ErrDowngrade, info.Version, r.Version)
		}
		if info.SecureVersion < r.SecureVersion {
			return fmt.Errorf("%w: secure_version %d ниже %d выпуска %s", ErrDowngrade,
				info.SecureVersion, r.SecureVersion, r.Version)
		}
	}
	return nil
}
