package domain

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Доменные ошибки модуля (00-conventions.md, раздел 8).
var (
	// ErrInvalidSubject — sub токена не идентификатор учётной записи
	// Keycloak (UUID).
	ErrInvalidSubject = errors.New("identity: sub — не идентификатор учётной записи")
	// ErrAccountNotFound — учётной записи нет у провайдера.
	ErrAccountNotFound = errors.New("identity: учётная запись не найдена у провайдера")
	// ErrProfileTenantMismatch — профиль пользователя принадлежит другой
	// организации: пользователь состоит в одной организации, и сменить её
	// профиль не может.
	ErrProfileTenantMismatch = errors.New("identity: профиль пользователя принадлежит другой организации")
)

// Status — состояние профиля (10g/03, ProfileStatus).
type Status string

// Состояния профиля.
const (
	StatusActive   Status = "ACTIVE"
	StatusDisabled Status = "DISABLED"
	// StatusAnonymized — персональные данные затёрты; идентификатор
	// сохранён для разрешения ссылок журнала аудита (FR-47).
	StatusAnonymized Status = "ANONYMIZED"
)

// Claims — утверждения провайдера, из которых строится профиль
// (10g/02, IdPClaims). Перечень закрыт: роль организации и платформенные
// права сюда не входят (10g/02, noRoleRule; identity.proto,
// ResolveSubjectRequest).
type Claims struct {
	Subject       string
	Email         string
	EmailVerified bool
	GivenName     string
	FamilyName    string
}

// Profile — профиль пользователя: строка profiles.profiles (10g/07) и
// сообщение alveola.identity.v1.Profile. Проекция учётной записи
// провайдера, а не мастер-запись (10g/03, projectionRule).
type Profile struct {
	UserID   uuid.UUID
	TenantID uuid.UUID
	// IdPSubjectID — sub; ключ связи с учётной записью — он, а не почта
	// (10g/02, subjectIsKey).
	IdPSubjectID string
	// Email — в нижнем регистре; в хранилище — только EmailCiphertext
	// (FR-28c, R0.10.8): проекция адреса из утверждений токена, открытым
	// текстом не сохраняется.
	Email           string
	EmailCiphertext []byte
	EmailVerified   bool
	DisplayName     string
	Status          Status
	CreatedAt       time.Time
	SyncedAt        time.Time
}

// EmailField — метка поля адреса в профиле (crypto.Field; FR-28c,
// R0.10.8). Поиска по адресу профиля нет — только шифротекст. Изменение
// метки делает нечитаемыми сохранённые адреса.
const EmailField = "alveola.profile-email.v1"

// ToProfile — профиль из утверждений c (10g/02, Mapper): чистая функция.
// Идентификатор пользователя — sub (00-conventions.md, раздел 9), почта —
// в нижнем регистре, отображаемое имя — имя и фамилия.
func ToProfile(c Claims, tenantID uuid.UUID, now time.Time) (Profile, error) {
	userID, err := uuid.Parse(c.Subject)
	if err != nil {
		return Profile{}, ErrInvalidSubject
	}
	now = now.UTC()
	return Profile{
		UserID:        userID,
		TenantID:      tenantID,
		IdPSubjectID:  c.Subject,
		Email:         strings.ToLower(strings.TrimSpace(c.Email)),
		EmailVerified: c.EmailVerified,
		DisplayName:   strings.TrimSpace(strings.TrimSpace(c.GivenName) + " " + strings.TrimSpace(c.FamilyName)),
		Status:        StatusActive,
		CreatedAt:     now,
		SyncedAt:      now,
	}, nil
}

// Account — учётная запись у провайдера (UserRepresentation Keycloak) в
// объёме, нужном платформе.
type Account struct {
	ID            string
	Email         string
	EmailVerified bool
	Enabled       bool
	// TenantID — атрибут tenant_id учётной записи; uuid.Nil — не задан.
	TenantID uuid.UUID
}
