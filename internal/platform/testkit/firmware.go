package testkit

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"hash/crc32"
	"math/big"
	"sync"
	"testing"
)

// Образы прошивки для тестов сервера OTA (R1.2.1): синтетический образ
// приложения ESP-IDF для ESP32-S3 с описанием приложения
// (esp_app_desc_t) и сектором подписи Secure Boot v2 — та же раскладка,
// что у app-signed.bin выпуска (espsecure.py sign_data --version 2;
// R1.0.3, раздел 4.5.2). Реализация независима от разбора в модуле
// device/provisioning: тест сверяет две реализации формата, а с
// эталонным инструментом — образ, подписанный espsecure.py
// (internal/device/provisioning/domain/testdata).

// FirmwareImage — параметры синтетического образа.
type FirmwareImage struct {
	// Version — PROJECT_VER (MAJOR.MINOR.PATCH).
	Version string
	// SecureVersion — secure_version (anti-rollback).
	SecureVersion uint32
	// Project — имя проекта; пусто — alveola-device.
	Project string
	// Chip — идентификатор чипа заголовка; 0 — ESP32-S3 (9).
	Chip uint16
	// Size — размер данных образа до подписи; 0 — 12 КБ. Дополняется до
	// кратного 4096.
	Size int
}

// Build — образ без подписи: заголовок esp_image_header_t, заголовок
// первого сегмента, esp_app_desc_t и данные-заполнитель.
func (f FirmwareImage) Build() []byte {
	project := f.Project
	if project == "" {
		project = "alveola-device"
	}
	chip := f.Chip
	if chip == 0 {
		chip = 9
	}
	size := f.Size
	if size == 0 {
		size = 12 << 10
	}
	img := bytes.Repeat([]byte{0xA5}, size)
	img[0] = 0xE9 // магия образа
	img[1] = 1    // один сегмент
	binary.LittleEndian.PutUint16(img[12:], chip)
	binary.LittleEndian.PutUint32(img[24:], 0x3C000020) // адрес загрузки сегмента
	binary.LittleEndian.PutUint32(img[28:], 256)        // длина сегмента
	d := img[32 : 32+256]
	clear(d)
	binary.LittleEndian.PutUint32(d[0:], 0xABCD5432)
	binary.LittleEndian.PutUint32(d[4:], f.SecureVersion)
	copy(d[16:48], f.Version)
	copy(d[48:80], project)
	copy(d[80:96], "00:00:00")
	copy(d[96:112], "Oct  5 2026")
	copy(d[112:144], "v5.5.5")
	return img
}

// SignFirmware подписывает образ ключами keys (до трёх) так же, как
// espsecure.py sign_data --version 2: данные дополняются 0xFF до кратного
// 4096, за ними — сектор подписи из блоков RSA-PSS (SHA-256, соль 32) с
// числами младшим байтом вперёд, CRC32 и дополнением, остаток сектора —
// 0xFF.
func SignFirmware(t testing.TB, img []byte, keys ...*rsa.PrivateKey) []byte {
	t.Helper()
	data := append([]byte(nil), img...)
	if pad := len(data) % 4096; pad != 0 {
		data = append(data, bytes.Repeat([]byte{0xFF}, 4096-pad)...)
	}
	digest := sha256.Sum256(data)
	sector := make([]byte, 0, 4096)
	for _, k := range keys {
		sig, err := rsa.SignPSS(rand.Reader, k, crypto.SHA256, digest[:], &rsa.PSSOptions{SaltLength: 32})
		if err != nil {
			t.Fatalf("testkit: подпись образа: %v", err)
		}
		blk := make([]byte, 0, 1216)
		blk = append(blk, 0xE7, 0x02, 0, 0)
		blk = append(blk, digest[:]...)
		blk = append(blk, le(k.N.FillBytes(make([]byte, 384)))...)
		blk = binary.LittleEndian.AppendUint32(blk, uint32(k.E)) // #nosec G115 -- экспонента 65537
		// R⁻¹ = 2^(2·3072) mod N и M′ = −N⁻¹ mod 2^32 — как у espsecure:
		// по ним считается дайджест ключа, прожигаемый в eFuse (R1.8.5
		// сверяет его с digests.txt партии).
		rinv := new(big.Int).Lsh(big.NewInt(1), 2*3072)
		rinv.Mod(rinv, k.N)
		word := new(big.Int).Lsh(big.NewInt(1), 32)
		mdash := new(big.Int).Sub(word, new(big.Int).ModInverse(new(big.Int).Mod(k.N, word), word))
		mdash.Mod(mdash, word)
		blk = append(blk, le(rinv.FillBytes(make([]byte, 384)))...)
		blk = binary.LittleEndian.AppendUint32(blk, uint32(mdash.Uint64())) // #nosec G115 -- M′ < 2^32 по построению
		blk = append(blk, le(sig)...)
		blk = binary.LittleEndian.AppendUint32(blk, crc32.ChecksumIEEE(blk))
		blk = append(blk, make([]byte, 16)...)
		sector = append(sector, blk...)
	}
	sector = append(sector, bytes.Repeat([]byte{0xFF}, 4096-len(sector))...)
	return append(data, sector...)
}

func le(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[len(b)-1-i] = c
	}
	return out
}

var firmwareKeys = sync.OnceValues(func() ([2]*rsa.PrivateKey, error) {
	var keys [2]*rsa.PrivateKey
	for i := range keys {
		k, err := rsa.GenerateKey(rand.Reader, 3072)
		if err != nil {
			return keys, err
		}
		keys[i] = k
	}
	return keys, nil
})

// FirmwareSigningKey — ключ подписи выпусков теста i (0 — основной, 1 —
// резервный; R1.0.3, раздел 4.5.1), RSA-3072, общий для процесса:
// порождение ключа занимает секунды.
func FirmwareSigningKey(t testing.TB, i int) *rsa.PrivateKey {
	t.Helper()
	keys, err := firmwareKeys()
	if err != nil {
		t.Fatalf("testkit: ключ подписи прошивки: %v", err)
	}
	return keys[i]
}

// FirmwarePublicPEM — открытые ключи keys в PEM (файл
// firmware.signing_keys_file: sb-pub-0.pem и sb-pub-1.pem подряд).
func FirmwarePublicPEM(t testing.TB, keys ...*rsa.PrivateKey) []byte {
	t.Helper()
	var out []byte
	for _, k := range keys {
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			t.Fatalf("testkit: открытый ключ подписи: %v", err)
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...)
	}
	return out
}
