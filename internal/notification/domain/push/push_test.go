package push_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/push"
)

func channel(p domain.PushProvider, status domain.VerificationStatus, verifiedAt time.Time) domain.ContactChannel {
	return domain.ContactChannel{ID: uuid.New(), Channel: domain.ChannelPush, PushProvider: p, Status: status,
		VerifiedAt: verifiedAt}
}

// TC-FR27a-01, US-606 (10d/05, residency): при токенах RuStore и FCM и
// подписке браузера оповещение уходит через RuStore Push — единственный
// провайдер без трансграничной передачи; порядок резерва — Web Push,
// APNs, FCM, HMS. Неподтверждённые и отозванные каналы, а также не push,
// не выбираются.
func TestSelect_ResidencyOrder(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	fcm := channel(domain.PushFCM, domain.StatusVerified, at)
	web := channel(domain.PushWebPush, domain.StatusVerified, at)
	apns := channel(domain.PushAPNS, domain.StatusVerified, at)
	hms := channel(domain.PushHMS, domain.StatusVerified, at)
	rustore := channel(domain.PushRuStore, domain.StatusVerified, at)
	pending := channel(domain.PushRuStore, domain.StatusPending, time.Time{})
	revoked := channel(domain.PushRuStore, domain.StatusRevoked, at)
	email := domain.ContactChannel{ID: uuid.New(), Channel: domain.ChannelEmail, Status: domain.StatusVerified}

	all := []domain.ContactChannel{email, hms, fcm, pending, web, revoked, apns, rustore}
	got, ok := push.Select(all)
	require.True(t, ok)
	assert.Equal(t, rustore.ID, got.ID, "RuStore Push — приоритет 0")

	var order []domain.PushProvider
	for _, c := range push.Order(all) {
		order = append(order, c.PushProvider)
	}
	assert.Equal(t, []domain.PushProvider{domain.PushRuStore, domain.PushWebPush, domain.PushAPNS, domain.PushFCM,
		domain.PushHMS}, order)

	_, ok = push.Select([]domain.ContactChannel{email, pending, revoked})
	assert.False(t, ok, "подтверждённых push-каналов нет")
}

// 10d/05, fallbackRule: после отказа выбранного провайдера — следующий
// по приоритету, по которому оповещению ещё ничего не ставилось; когда
// перепробованы все — резерва нет.
func TestFallback_NextUntried(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	rustore := channel(domain.PushRuStore, domain.StatusVerified, at)
	fcm := channel(domain.PushFCM, domain.StatusVerified, at)
	web := channel(domain.PushWebPush, domain.StatusVerified, at)
	all := []domain.ContactChannel{fcm, web, rustore}

	next, ok := push.Fallback(all, map[uuid.UUID]bool{rustore.ID: true})
	require.True(t, ok)
	assert.Equal(t, web.ID, next.ID)
	next, ok = push.Fallback(all, map[uuid.UUID]bool{rustore.ID: true, web.ID: true})
	require.True(t, ok)
	assert.Equal(t, fcm.ID, next.ID)
	_, ok = push.Fallback(all, map[uuid.UUID]bool{rustore.ID: true, web.ID: true, fcm.ID: true})
	assert.False(t, ok)
}

// Два канала одного провайдера (два браузера, два телефона): первым — тот,
// что подтверждён позже; неизвестный провайдер — после всех известных.
func TestOrder_SameProviderNewestFirst(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	older := channel(domain.PushWebPush, domain.StatusVerified, at)
	newer := channel(domain.PushWebPush, domain.StatusVerified, at.Add(time.Hour))
	unknown := channel(domain.PushProvider("FUTURE"), domain.StatusVerified, at.Add(2*time.Hour))
	got := push.Order([]domain.ContactChannel{unknown, older, newer})
	require.Len(t, got, 3)
	assert.Equal(t, []uuid.UUID{newer.ID, older.ID, unknown.ID}, []uuid.UUID{got[0].ID, got[1].ID, got[2].ID})
	assert.Equal(t, 5, push.Rank(domain.PushProvider("FUTURE")))
}
