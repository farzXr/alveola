package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Запись действия в REST-контракте: объект и событие через точку по
// последнему подчёркиванию; обратное преобразование — то же действие для
// каждого значения перечня; неизвестная запись — ошибка.
func TestActivityAction_Wire(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "site_role.granted", ActivitySiteRoleGranted.Wire())
	assert.Equal(t, "device_site.changed", ActivityDeviceSiteChanged.Wire())
	assert.Equal(t, "device_certificate.revoked", ActivityDeviceCertificateRevoked.Wire())
	assert.Equal(t, "role.granted", ActivityRoleGranted.Wire())
	seen := map[string]bool{}
	for _, a := range ActivityActions {
		got, err := ParseWireActivity(a.Wire())
		require.NoError(t, err)
		assert.Equal(t, a, got)
		assert.False(t, seen[a.Wire()], "запись %s неоднозначна", a.Wire())
		seen[a.Wire()] = true
	}
	_, err := ParseWireActivity("device.stolen")
	require.ErrorIs(t, err, ErrUnknownActivity)
	_, err = ParseActivityAction("ROLE_GRANTED ")
	require.ErrorIs(t, err, ErrUnknownActivity)
}

func validActivity() Activity {
	return Activity{ID: uuid.New(), TenantID: uuid.New(), ActorType: ActivityActorUser, ActorID: uuid.NewString(),
		Action: ActivityRuleCreated, TargetType: TargetRule, TargetID: uuid.NewString(), OccurredAt: now}
}

// US-705: субъект журнала организации — пользователь (идентификатор —
// UUID) либо автоматика (имя процесса); сотрудник платформы в журнал
// организации не входит. Действие и тип объекта — из перечней; длинные
// поля (произвольный текст вместо кода) отвергаются.
func TestActivity_Validate(t *testing.T) {
	t.Parallel()
	require.NoError(t, validActivity().Validate())
	system := validActivity()
	system.ActorType, system.ActorID = ActivityActorSystem, "monitoring"
	require.NoError(t, system.Validate())

	for name, mutate := range map[string]func(*Activity){
		"сотрудник платформы":   func(a *Activity) { a.ActorType, a.ActorID = "PLATFORM_OPERATOR", "op-7" },
		"пользователь без UUID": func(a *Activity) { a.ActorID = "anna" },
		"автоматика без имени":  func(a *Activity) { a.ActorType, a.ActorID = ActivityActorSystem, "" },
		"нет события":           func(a *Activity) { a.ID = uuid.Nil },
		"нет организации":       func(a *Activity) { a.TenantID = uuid.Nil },
		"нет момента":           func(a *Activity) { a.OccurredAt = time.Time{} },
		"неизвестное действие":  func(a *Activity) { a.Action = "RULE_STOLEN" },
		"неизвестный объект":    func(a *Activity) { a.TargetType = "tenant" },
		"длинный код":           func(a *Activity) { a.ReasonCode = strings.Repeat("x", 101) },
	} {
		a := validActivity()
		mutate(&a)
		assert.ErrorIs(t, a.Validate(), ErrInvalidActivity, name)
	}
}
