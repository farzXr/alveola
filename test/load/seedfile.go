package load

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// SeedFile — результат подготовки стенда (TestSeed): его читают
// TestMQTTLoad и сценарий k6 (test/load/k6/api.js). Содержит сессии BFF и
// операционные сертификаты устройств с ключами — файл создаётся с правами
// 0600 в dist/ (вне git).
type SeedFile struct {
	// Origin — внешний адрес API стенда (http.public_base_url): Origin
	// изменяющих запросов k6.
	Origin        string             `json:"origin"`
	CreatedAt     time.Time          `json:"createdAt"`
	Organizations []SeedOrganization `json:"organizations"`
}

// SeedOrganization — организация с владельцем и устройствами.
type SeedOrganization struct {
	ID         string `json:"id"`
	OwnerEmail string `json:"ownerEmail"`
	// Cookie — заголовок Cookie сессии BFF владельца (кука сессии и
	// кука CSRF), CSRF — значение для X-CSRF-Token.
	Cookie  string       `json:"cookie"`
	CSRF    string       `json:"csrf"`
	Devices []SeedDevice `json:"devices"`
	// Sites — площадки организации (R1.8.6, G6-11: фильтр площадки):
	// устройства распределены по ним по очереди. Пусто — профиль R0 без
	// площадок (LOAD_SITES=0).
	Sites []SeedSite `json:"sites,omitempty"`
	// SiteMember — участник без роли организации, наблюдатель первой
	// площадки: область действия его запросов разрешается по площадкам
	// (FR-55), а не по организации.
	SiteMember *SeedMember `json:"siteMember,omitempty"`
}

// SeedSite — площадка организации.
type SeedSite struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SeedMember — участник с ролью только на площадке SiteID и его сессия
// BFF (как у владельца).
type SeedMember struct {
	Email  string `json:"email"`
	UserID string `json:"userId"`
	SiteID string `json:"siteId"`
	Cookie string `json:"cookie"`
	CSRF   string `json:"csrf"`
}

// SeedDevice — устройство, привязанное к организации, с правилом
// «CO₂ > 1000 ppm» и операционным сертификатом для слушателя устройств
// (mTLS, R1.1.4).
type SeedDevice struct {
	ID     string `json:"id"`
	Serial string `json:"serial"`
	RuleID string `json:"ruleId"`
	// CertPEM — операционный сертификат с цепочкой, KeyPEM — его ключ
	// (PKCS#8): выпущены удостоверяющим центром стенда при подготовке.
	CertPEM string `json:"certPem"`
	KeyPEM  string `json:"keyPem"`
	// SiteID — площадка устройства (пусто без площадок).
	SiteID string `json:"siteId,omitempty"`
	// Alerting — устройство чередует показание выше порога и два ниже:
	// каждые три показания тревога создаётся и закрывается (источник
	// наблюдений NFR-PERF-1).
	Alerting bool `json:"alerting"`
}

// Write сохраняет файл подготовки с правами 0600.
func (s SeedFile) Write(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// ReadSeedFile читает файл подготовки.
func ReadSeedFile(path string) (SeedFile, error) {
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return SeedFile{}, fmt.Errorf("файл подготовки (make load-seed): %w", err)
	}
	var s SeedFile
	if err := json.Unmarshal(b, &s); err != nil {
		return SeedFile{}, fmt.Errorf("файл подготовки %s: %w", path, err)
	}
	return s, nil
}
