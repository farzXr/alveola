package sim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"alveola/internal/device/provisioning/domain"
)

// Обновление прошивки по воздуху так, как его выполняет прошивка
// firmware/alveola-device (main/ota.c и components/alveola_core/ota.c;
// R1.2.1–R1.2.2) — эмуляция устройства партии для проверки процедуры
// выката (R1.8.5) без плат: проверка предложения (версия новее, не ниже
// eFuse SECURE_VERSION, помещается в партицию), загрузка с проверкой
// описания приложения и SHA-256, проверка подписи Secure Boot v2 по
// выжженным дайджестам ключей (как esp_ota_end и загрузчик), самопроверка
// после перезагрузки (подтверждение повышает eFuse SECURE_VERSION) либо
// откат, отчёт серверу. Причины отказа — те же строки, что шлёт прошивка.

// PartitionSize — размер партиции приложения ota_0/ota_1 (partitions.csv).
const PartitionSize = 3 << 20

// Причины отказа отчёта failed — как у прошивки.
const (
	ReasonNotNewer        = "NOT_NEWER"
	ReasonSecureVersion   = "SECURE_VERSION_BELOW_EFUSE"
	ReasonTooLarge        = "IMAGE_TOO_LARGE"
	ReasonMismatch        = "IMAGE_MISMATCH"
	ReasonSHA256          = "SHA256_MISMATCH"
	ReasonValidateFailed  = "ESP_ERR_OTA_VALIDATE_FAILED"
	ReasonFetch           = "ESP_ERR_HTTP_FETCH"
	ReasonRolledBackAbort = "ESP_OTA_IMG_ABORTED"
)

// Fault — неисправность нового образа на устройстве эмуляции.
type Fault string

// Неисправности.
const (
	// FaultNone — образ проходит самопроверку.
	FaultNone Fault = ""
	// FaultSelfTest — образ не проходит самопроверку (нет подключения к
	// брокеру после загрузки): загрузчик откатывает на прежнюю партицию,
	// eFuse не меняется, отчёт rolledBack.
	FaultSelfTest Fault = "self-test"
)

// Device — состояние устройства партии для обновления: работающая версия,
// eFuse SECURE_VERSION и дайджесты ключей Secure Boot (SECURE_BOOT_DIGEST0/1).
type Device struct {
	Version       string
	SecureVersion int
	// BurnedKeyDigests — digests.txt выпуска, которым устройство
	// подготовлено (R1.0.3, раздел 4.4).
	BurnedKeyDigests []string
	// Fault — неисправность следующего образа.
	Fault Fault
}

// OTAConfig — обновление через точку входа устройств.
type OTAConfig struct {
	// URL — точка входа устройств (без /api/v1).
	URL string
	// ServerName — имя в сертификате точки входа; пусто — хост из URL.
	ServerName string
	// Roots — корень серверов.
	Roots *x509.CertPool
	// Certificate — операционный сертификат устройства.
	Certificate tls.Certificate
}

// OTAResult — исход одного цикла проверки обновления.
type OTAResult struct {
	// Offered — сервер предложил выпуск.
	Offered bool
	// Version — версия предложенного выпуска.
	Version string
	// Outcome — отчёт серверу: succeeded, failed, rolledBack; пусто —
	// предложения не было.
	Outcome domain.Outcome
	// Reason — причина отказа отчёта.
	Reason string
}

// ErrOTA — точка входа ответила не так, как ждёт прошивка.
var ErrOTA = errors.New("sim: обновление прошивки")

type offer struct {
	ReleaseID     string `json:"releaseId"`
	Version       string `json:"version"`
	SecureVersion int    `json:"secureVersion"`
	SizeBytes     int    `json:"sizeBytes"`
	SHA256        string `json:"sha256"`
	ImagePath     string `json:"imagePath"`
}

// Update — один цикл проверки обновления (check_and_update прошивки):
// при предложении — загрузка, «перезагрузка» и отчёт; d меняется так, как
// изменилось бы устройство (версия, eFuse SECURE_VERSION).
func Update(ctx context.Context, cfg OTAConfig, d *Device) (OTAResult, error) {
	c, base, err := otaClient(cfg)
	if err != nil {
		return OTAResult{}, err
	}
	defer c.CloseIdleConnections()
	status, body, err := otaDo(ctx, c, http.MethodGet,
		base+"/api/v1/devices/firmware/update?currentVersion="+url.QueryEscape(d.Version), nil)
	if err != nil {
		return OTAResult{}, err
	}
	switch status {
	case http.StatusNoContent:
		return OTAResult{}, nil
	case http.StatusOK:
	default:
		return OTAResult{}, fmt.Errorf("%w: проверка обновления: %d %s", ErrOTA, status, body)
	}
	var o offer
	if err := json.Unmarshal(body, &o); err != nil {
		return OTAResult{}, fmt.Errorf("%w: предложение не разбирается: %w", ErrOTA, err)
	}
	res := OTAResult{Offered: true, Version: o.Version}
	reason, newSV := install(ctx, c, base, o, d)
	switch {
	case reason != "":
		res.Outcome, res.Reason = domain.OutcomeFailed, reason
	case d.Fault == FaultSelfTest:
		// Самопроверка не прошла: откат, eFuse не меняется.
		res.Outcome, res.Reason = domain.OutcomeRolledBack, ReasonRolledBackAbort
	default:
		// Подтверждение образа повышает eFuse SECURE_VERSION необратимо.
		d.Version = o.Version
		d.SecureVersion = max(d.SecureVersion, newSV)
		res.Outcome = domain.OutcomeSucceeded
	}
	return res, report(ctx, c, base, o.ReleaseID, res.Outcome, res.Reason)
}

// install — проверки и загрузка образа; пусто — образ записан и
// подпись принята, newSV — его secure_version.
func install(ctx context.Context, c *http.Client, base string, o offer, d *Device) (string, int) {
	cur, err := domain.ParseVersion(d.Version)
	next, nerr := domain.ParseVersion(o.Version)
	switch {
	case err != nil || nerr != nil || next.Compare(cur) <= 0:
		return ReasonNotNewer, 0
	case o.SecureVersion < d.SecureVersion:
		return ReasonSecureVersion, 0
	case o.SizeBytes <= 0 || o.SizeBytes > PartitionSize:
		return ReasonTooLarge, 0
	case !strings.HasPrefix(o.ImagePath, "/api/v1/") || strings.Contains(o.ImagePath, ".."):
		return ReasonMismatch, 0
	}
	status, img, err := otaDo(ctx, c, http.MethodGet, base+o.ImagePath, nil)
	if err != nil || status != http.StatusOK {
		return ReasonFetch, 0
	}
	info, err := domain.AppDescription(img)
	if err != nil || info.Version.String() != o.Version || info.SecureVersion != o.SecureVersion {
		return ReasonMismatch, 0
	}
	if info.SecureVersion < d.SecureVersion {
		return ReasonSecureVersion, 0
	}
	sum := sha256.Sum256(img)
	if len(img) != o.SizeBytes || hex.EncodeToString(sum[:]) != o.SHA256 {
		return ReasonSHA256, 0
	}
	if _, err := domain.VerifyBurned(img, d.BurnedKeyDigests); err != nil {
		return ReasonValidateFailed, 0
	}
	return "", info.SecureVersion
}

// WireOutcome — исход в теле reportFirmwareUpdate (FirmwareUpdateReport.outcome
// контракта): прошивка шлёт succeeded, failed, rolledBack.
var WireOutcome = map[domain.Outcome]string{
	domain.OutcomeSucceeded:  "succeeded",
	domain.OutcomeFailed:     "failed",
	domain.OutcomeRolledBack: "rolledBack",
}

// report — reportFirmwareUpdate.
func report(ctx context.Context, c *http.Client, base, release string, outcome domain.Outcome, reason string) error {
	body, err := json.Marshal(map[string]string{"releaseId": release, "outcome": WireOutcome[outcome], "reason": reason})
	if err != nil {
		return err
	}
	status, resp, err := otaDo(ctx, c, http.MethodPost, base+"/api/v1/devices/firmware/report", body)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("%w: отчёт: %d %s", ErrOTA, status, resp)
	}
	return nil
}

func otaClient(cfg OTAConfig) (*http.Client, string, error) {
	base := strings.TrimSuffix(cfg.URL, "/")
	u, err := url.Parse(base)
	if err != nil {
		return nil, "", fmt.Errorf("sim: адрес точки входа: %w", err)
	}
	serverName := cfg.ServerName
	if serverName == "" {
		serverName = u.Hostname()
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: cfg.Roots, ServerName: serverName,
		Certificates: []tls.Certificate{cfg.Certificate}, MinVersion: tls.VersionTLS12}}
	return &http.Client{Transport: tr, Timeout: time.Minute}, base, nil
}

func otaDo(ctx context.Context, c *http.Client, method, target string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("sim: точка входа устройств: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(resp.Body, PartitionSize+1))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}
