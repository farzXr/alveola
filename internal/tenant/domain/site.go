package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Ошибки площадок (00-conventions.md, раздел 8).
var (
	// ErrSiteNotFound — площадки нет в организации контекста, она чужая
	// или архивирована (удаляется): для вызывающего это одно и то же
	// (FR-51; tenant.proto, GetSite).
	ErrSiteNotFound = errors.New("tenant: площадка не найдена")
	// ErrInvalidSiteName — имя площадки пусто или длиннее 100 символов.
	ErrInvalidSiteName = errors.New("tenant: имя площадки — от 1 до 100 символов")
	// ErrInvalidSiteDescription — описание длиннее 500 символов.
	ErrInvalidSiteDescription = errors.New("tenant: описание площадки — до 500 символов")
	// ErrSiteNameTaken — в организации уже есть площадка с таким именем
	// (06-data-contracts.md, раздел 4.1.1: имя уникально в организации).
	ErrSiteNameTaken = errors.New("tenant: площадка с таким именем уже есть")
	// ErrSiteNotEmpty — на площадку ссылаются устройства или правила
	// площадки: удаление запрещено (FR-59).
	ErrSiteNotEmpty = errors.New("tenant: на площадку есть ссылки")
)

// Пределы полей площадки (ограничения tenants.sites).
const (
	SiteNameMaxLen        = 100
	SiteDescriptionMaxLen = 500
)

// Site — площадка: единица разграничения доступа внутри организации
// (BR-28; 06-data-contracts.md, раздел 4.1, SITES).
type Site struct {
	ID          uuid.UUID
	TenantID    uuid.UUID
	Name        string
	Description string
	CreatedAt   time.Time
	// ArchivedAt — площадка удаляется (06, раздел 4.1.1, п. 2): новых
	// ссылок на неё нет; нулевое — действующая.
	ArchivedAt time.Time
}

// NewSite проверяет поля и возвращает новую площадку. Пробелы по краям
// имени и описания отбрасываются.
func NewSite(id, tenantID uuid.UUID, name, description string, now time.Time) (Site, error) {
	s := Site{ID: id, TenantID: tenantID, CreatedAt: now.UTC()}
	if err := s.Rename(name, &description); err != nil {
		return Site{}, err
	}
	return s, nil
}

// Rename меняет имя и, если description не nil, описание (пустое —
// очистить): FR-53, операция updateSite.
func (s *Site) Rename(name string, description *string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > SiteNameMaxLen {
		return ErrInvalidSiteName
	}
	if description != nil {
		d := strings.TrimSpace(*description)
		if utf8.RuneCountInString(d) > SiteDescriptionMaxLen {
			return ErrInvalidSiteDescription
		}
		s.Description = d
	}
	s.Name = name
	return nil
}

// ETag — версия представления площадки (Site.etag; заголовок ETag и
// If-Match updateSite): хеш изменяемых полей. По содержимому, а не по
// времени — то же обоснование, что у правил (00-conventions.md, раздел
// 14): два изменения в одну микросекунду дали бы одну версию.
func (s Site) ETag() string {
	sum := sha256.Sum256([]byte(s.ID.String() + "|" + s.Name + "|" + s.Description))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
