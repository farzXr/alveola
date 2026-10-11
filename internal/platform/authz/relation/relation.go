// Package relation — запись отношений движка авторизации через
// исходящую таблицу модуля-владельца данных (authorization-model.md,
// раздел 4; transactional-outbox.puml; R1.3.2).
//
// Отношения пишутся ТОЛЬКО так: модуль добавляет запись вида RELATION в
// свою исходящую таблицу в транзакции доменного изменения, а в движок её
// переносит публикатор отношений — отдельный процесс, единственный, у
// кого есть код записи в движок (alveola outbox-publisher). Прямой вызов
// движка из обработчика запроса при сетевом сбое между COMMIT и вызовом
// оставил бы расхождение навсегда.
//
// Тело записи — изменение (Change) в терминах модели Zanzibar, не
// привязанных к конкретному движку: сущность, отношение, субъект. Перевод
// в API движка — у адаптера публикатора (platform/authz/permify), поэтому
// замена движка (риск R-13) не меняет ни модулей, ни их записей.
package relation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/outbox"
)

// TypeUser — тип субъекта «пользователь» схемы отношений; остальные типы
// — значения authz.ResourceType.
const TypeUser = "user"

// Отношения схемы, которые пишут модули: организация площадки и
// устройства, площадка устройства. Роли — отношения с именем роли в
// нижнем регистре (OrgRelation).
const (
	RelOrganization = "organization"
	RelSite         = "site"
)

// Entity — сущность: тип и идентификатор.
type Entity struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Subject — субъект отношения: пользователь либо сущность.
type Subject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Tuple — кортеж «entity#relation@subject».
type Tuple struct {
	Entity   Entity  `json:"entity"`
	Relation string  `json:"relation"`
	Subject  Subject `json:"subject"`
}

// String — кортеж в нотации Zanzibar: organization:T#admin@user:U.
func (t Tuple) String() string {
	return t.Entity.Type + ":" + t.Entity.ID + "#" + t.Relation + "@" + t.Subject.Type + ":" + t.Subject.ID
}

// Filter — отбор удаляемых кортежей; пустое поле — любое значение. Тип
// сущности и идентификаторы сущностей либо субъектов обязательны
// (Validate): фильтр без них удалил бы отношения всех организаций.
type Filter struct {
	EntityType  string   `json:"entity_type"`
	EntityIDs   []string `json:"entity_ids,omitempty"`
	Relation    string   `json:"relation,omitempty"`
	SubjectType string   `json:"subject_type,omitempty"`
	SubjectIDs  []string `json:"subject_ids,omitempty"`
}

// Change — тело записи RELATION: сначала удаляются кортежи по фильтру
// Delete, затем записывается Write. Удаление и запись в ОДНОЙ записи —
// смена значения «однозначного» отношения (роль пользователя в
// организации, площадка устройства): движок не держит такое отношение
// единственным сам, и запись нового без удаления прежнего оставила бы
// устройство на двух площадках (authorization-model.md, раздел 4).
// Применение идемпотентно: повтор даёт то же состояние.
type Change struct {
	Delete *Filter `json:"delete,omitempty"`
	Write  *Tuple  `json:"write,omitempty"`
}

// Ошибки разбора и проверки изменения — дефект записи: движок отвергал бы
// её всегда, и повтор не поможет.
var (
	ErrEmptyChange = errors.New("relation: изменение без удаления и записи")
	ErrBadFilter   = errors.New("relation: фильтр удаления без типа сущности или без идентификаторов")
	ErrBadTuple    = errors.New("relation: кортеж с пустым типом, отношением или идентификатором")
)

// Validate — структурная проверка; соответствие схеме проверяет адаптер
// движка.
func (c Change) Validate() error {
	if c.Delete == nil && c.Write == nil {
		return ErrEmptyChange
	}
	if d := c.Delete; d != nil {
		if d.EntityType == "" || (len(d.EntityIDs) == 0 && len(d.SubjectIDs) == 0) {
			return ErrBadFilter
		}
	}
	if w := c.Write; w != nil {
		if w.Entity.Type == "" || w.Entity.ID == "" || w.Relation == "" || w.Subject.Type == "" || w.Subject.ID == "" {
			return ErrBadTuple
		}
	}
	return nil
}

// op — операция записи outbox: WRITE, если что-то записывается, иначе
// DELETE.
func (c Change) op() outbox.Op {
	if c.Write != nil {
		return outbox.OpWrite
	}
	return outbox.OpDelete
}

// Decode разбирает тело записи RELATION.
func Decode(payload []byte) (Change, error) {
	var c Change
	if err := json.Unmarshal(payload, &c); err != nil {
		return Change{}, fmt.Errorf("relation: тело записи: %w", err)
	}
	return c, c.Validate()
}

// Приоритеты записей outbox (06-data-contracts.md, раздел 4.1.2, колонка
// priority): отзыв прав публикуется раньше выдачи — между РАЗНЫМИ
// ключами; внутри ключа порядок задаёт seq.
const (
	PriorityRevoke int16 = 10
	PriorityGrant  int16 = 0
)

// Ключи упорядочивания (relation_key) — «ячейка» однозначного отношения:
// все изменения одной ячейки применяются строго в порядке seq, поэтому
// повтор выдачи после применённого отзыва не восстанавливает отозванное
// (transactional-outbox.puml).

// OrgRoleKey — роль пользователя userID в организации tenantID.
func OrgRoleKey(tenantID, userID uuid.UUID) string {
	return string(authz.ResourceOrganization) + ":" + tenantID.String() + "#role@" + TypeUser + ":" + userID.String()
}

// DeviceOrganizationKey — организация устройства.
func DeviceOrganizationKey(deviceID uuid.UUID) string {
	return string(authz.ResourceDevice) + ":" + deviceID.String() + "#" + RelOrganization
}

// DeviceSiteKey — площадка устройства.
func DeviceSiteKey(deviceID uuid.UUID) string {
	return string(authz.ResourceDevice) + ":" + deviceID.String() + "#" + RelSite
}

// SiteOrganizationKey — организация площадки и все отношения площадки
// при её удалении (R1.3.5).
func SiteOrganizationKey(siteID uuid.UUID) string {
	return string(authz.ResourceSite) + ":" + siteID.String() + "#" + RelOrganization
}

// SiteRoleKey — роль пользователя userID на площадке siteID (R1.3.6): одна
// ячейка на пару, как у роли организации, — роль на площадке у
// пользователя одна (UNIQUE (tenant_id, user_id, site_id)).
func SiteRoleKey(siteID, userID uuid.UUID) string {
	return string(authz.ResourceSite) + ":" + siteID.String() + "#role@" + TypeUser + ":" + userID.String()
}

// OrgRelation — отношение роли организации в схеме: OWNER → owner.
func OrgRelation(r authz.OrgRole) string { return strings.ToLower(string(r)) }

// SiteRelation — отношение роли площадки в схеме: ADMIN → admin.
func SiteRelation(r authz.SiteRole) string { return strings.ToLower(string(r)) }

// Writer — запись отношений в исходящую таблицу одной схемы.
type Writer struct {
	w *outbox.Writer
}

// NewWriter возвращает Writer таблицы t.outbox.
func NewWriter(t outbox.Table, clk clock.Clock) (*Writer, error) {
	w, err := outbox.NewWriter(t, clk)
	if err != nil {
		return nil, err
	}
	return &Writer{w: w}, nil
}

// Table — таблица, в которую пишет Writer.
func (w *Writer) Table() outbox.Table { return w.w.Table() }

// Enqueue добавляет изменение c ячейки key в транзакции tx доменного
// изменения (InTenantTx с контекстом tenantID). Для изменений по фактам
// домена — методы ниже; Enqueue напрямую — для исправлений сверки
// (R1.3.4).
func (w *Writer) Enqueue(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, key string, priority int16, c Change) error {
	if err := c.Validate(); err != nil {
		return err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("relation: тело записи: %w", err)
	}
	_, err = w.w.Enqueue(ctx, tx, outbox.Message{
		TenantID: tenantID, Key: key, Kind: outbox.KindRelation, Op: c.op(), Priority: priority, Payload: payload,
	})
	return err
}

// SetOrgRole — роль пользователя в организации стала role (создание
// организации, принятие приглашения, смена роли; authorization-model.md,
// раздел 4): прежняя роль удаляется и новая записывается одной записью с
// одним ключом. Приоритет — как у отзыва: смена роли бывает понижением.
func (w *Writer) SetOrgRole(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, role authz.OrgRole) error {
	org := tenantID.String()
	return w.Enqueue(ctx, tx, tenantID, OrgRoleKey(tenantID, userID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceOrganization), EntityIDs: []string{org},
			SubjectType: TypeUser, SubjectIDs: []string{userID.String()}},
		Write: &Tuple{Entity: Entity{Type: string(authz.ResourceOrganization), ID: org},
			Relation: OrgRelation(role), Subject: Subject{Type: TypeUser, ID: userID.String()}},
	})
}

// RemoveOrgMember — пользователь исключён из организации (10e/08,
// removeFlow, шаг 5) либо лишён роли уровня организации (R1.3.6):
// удаляются все его отношения с организацией. Роли на площадках
// удаляются по своим ключам (RemoveSiteRole).
func (w *Writer) RemoveOrgMember(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	return w.Enqueue(ctx, tx, tenantID, OrgRoleKey(tenantID, userID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceOrganization), EntityIDs: []string{tenantID.String()},
			SubjectType: TypeUser, SubjectIDs: []string{userID.String()}},
	})
}

// BindDevice — устройство привязано к организации (FR-14):
// device:D#organization@organization:T вместо прежней организации, если
// запись о ней почему-то осталась.
func (w *Writer) BindDevice(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error {
	dev := deviceID.String()
	return w.Enqueue(ctx, tx, tenantID, DeviceOrganizationKey(deviceID), PriorityGrant, Change{
		Delete: &Filter{EntityType: string(authz.ResourceDevice), EntityIDs: []string{dev}, Relation: RelOrganization},
		Write: &Tuple{Entity: Entity{Type: string(authz.ResourceDevice), ID: dev}, Relation: RelOrganization,
			Subject: Subject{Type: string(authz.ResourceOrganization), ID: tenantID.String()}},
	})
}

// UnbindDevice — устройство отвязано (FR-14b, FR-34): удаляются его
// организация и площадка — двумя записями своих ключей, в порядке
// «организация, площадка» (один порядок ключей во всех транзакциях
// исключает взаимную блокировку консультативных блокировок outbox).
func (w *Writer) UnbindDevice(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error {
	dev := deviceID.String()
	if err := w.Enqueue(ctx, tx, tenantID, DeviceOrganizationKey(deviceID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceDevice), EntityIDs: []string{dev}, Relation: RelOrganization},
	}); err != nil {
		return err
	}
	return w.Enqueue(ctx, tx, tenantID, DeviceSiteKey(deviceID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceDevice), EntityIDs: []string{dev}, Relation: RelSite},
	})
}

// AddSite — площадка создана (FR-53; authorization-model.md, раздел 4):
// site:S#organization@organization:T. Без этого отношения права уровня
// организации на площадку и её устройства не вычисляются.
func (w *Writer) AddSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error {
	return w.Enqueue(ctx, tx, tenantID, SiteOrganizationKey(siteID), PriorityGrant, Change{
		Write: &Tuple{Entity: Entity{Type: string(authz.ResourceSite), ID: siteID.String()}, Relation: RelOrganization,
			Subject: Subject{Type: string(authz.ResourceOrganization), ID: tenantID.String()}},
	})
}

// RemoveSite — площадка удалена (FR-59): все отношения площадки —
// организация и роли на ней (authorization-model.md, раздел 4: «удаление
// site:S#organization и всех site:S#*@user:*»).
func (w *Writer) RemoveSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error {
	return w.Enqueue(ctx, tx, tenantID, SiteOrganizationKey(siteID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceSite), EntityIDs: []string{siteID.String()}},
	})
}

// SetSiteRole — роль пользователя userID на площадке siteID стала role
// (GrantSiteRole, R1.3.6; authorization-model.md, раздел 4): все прежние
// отношения пользователя с площадкой удаляются и новая роль записывается
// одной записью ключа SiteRoleKey. Приоритет — как у отзыва: замена роли
// бывает понижением.
func (w *Writer) SetSiteRole(ctx context.Context, tx pgx.Tx, tenantID, siteID, userID uuid.UUID, role authz.SiteRole) error {
	site := siteID.String()
	return w.Enqueue(ctx, tx, tenantID, SiteRoleKey(siteID, userID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceSite), EntityIDs: []string{site},
			SubjectType: TypeUser, SubjectIDs: []string{userID.String()}},
		Write: &Tuple{Entity: Entity{Type: string(authz.ResourceSite), ID: site},
			Relation: SiteRelation(role), Subject: Subject{Type: TypeUser, ID: userID.String()}},
	})
}

// RemoveSiteRole — роль пользователя userID на площадке siteID отозвана
// (RevokeSiteRole), пользователь исключён или площадка удалена (R1.3.6):
// удаляются все отношения пользователя с площадкой — записью того же
// ключа, что и выдача, поэтому ожидающая публикации выдача не переживёт
// отзыв.
func (w *Writer) RemoveSiteRole(ctx context.Context, tx pgx.Tx, tenantID, siteID, userID uuid.UUID) error {
	return w.Enqueue(ctx, tx, tenantID, SiteRoleKey(siteID, userID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceSite), EntityIDs: []string{siteID.String()},
			SubjectType: TypeUser, SubjectIDs: []string{userID.String()}},
	})
}

// SetDeviceSite — устройство закреплено за площадкой либо перенесено на
// другую (FR-54; AssignDeviceToSite): прежняя площадка удаляется и новая
// записывается одной записью ключа площадки устройства — устройство не
// бывает на двух площадках (BR-28). Приоритет — как у отзыва: перенос
// отнимает доступ у сотрудников прежней площадки.
func (w *Writer) SetDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID, siteID uuid.UUID) error {
	dev := deviceID.String()
	return w.Enqueue(ctx, tx, tenantID, DeviceSiteKey(deviceID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceDevice), EntityIDs: []string{dev}, Relation: RelSite},
		Write: &Tuple{Entity: Entity{Type: string(authz.ResourceDevice), ID: dev}, Relation: RelSite,
			Subject: Subject{Type: string(authz.ResourceSite), ID: siteID.String()}},
	})
}

// DetachDeviceSite — устройство откреплено (DetachDeviceFromSite):
// нераспределённое устройство доступно только ролям уровня организации
// (FR-10a).
func (w *Writer) DetachDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error {
	return w.Enqueue(ctx, tx, tenantID, DeviceSiteKey(deviceID), PriorityRevoke, Change{
		Delete: &Filter{EntityType: string(authz.ResourceDevice), EntityIDs: []string{deviceID.String()}, Relation: RelSite},
	})
}
