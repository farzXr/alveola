// Package push — выбор провайдера push (C4 L4
// 10d/05-push-provider-selector.puml; FR-27a, US-606, NFR-COMPL-2).
//
// У пользователя бывает несколько подтверждённых push-каналов: подписка
// браузера (Web Push), токен приложения для Android с магазином RuStore
// (RuStore Push) либо с сервисами Google (FCM), токен приложения для iOS
// (APNs). Оповещение уходит по ОДНОМУ из них — первому в порядке
// резидентности (selectionRule: дублирование на все устройства — шум, а
// не надёжность); при отказе выбранного — по следующему (fallbackRule:
// отказ одного провайдера — не отказ канала push).
//
// Провайдер берётся из поля канала (ContactChannel.PushProvider), а не
// выводится из формата токена (10d/05: вывод по формату неявен и
// ломается при смене формата у провайдера).
package push

import (
	"slices"

	"github.com/google/uuid"

	"alveola/internal/notification/domain"
)

// Rank — место провайдера в порядке резидентности (10d/05, residency):
// меньше — раньше. RuStore Push — единственный канал без трансграничной
// передачи (08, раздел 5.7, мера 5): приоритет 0. Web Push — передача
// есть, но содержимое зашифровано ключом браузера и посреднику
// недоступно: 1. APNs и FCM — посредник вне РФ видит текст уведомления:
// 2 и 3 (APNs раньше FCM: у устройства iOS другого провайдера нет, а FCM
// — резерв к RuStore на том же Android). HMS (сервисов Huawei, КНР) —
// после FCM. Неизвестный провайдер — последним: значение, добавленное
// позже, не должно разбираться старым кодом как самое приоритетное.
func Rank(p domain.PushProvider) int {
	switch p {
	case domain.PushRuStore:
		return 0
	case domain.PushWebPush:
		return 1
	case domain.PushAPNS:
		return 2
	case domain.PushFCM:
		return 3
	case domain.PushHMS:
		return 4
	default:
		return 5
	}
}

// Order — подтверждённые действующие push-каналы из channels в порядке
// выбора: по Rank; у одного провайдера — подтверждённый позже первым
// (последнее подключённое устройство вероятнее в руках пользователя),
// затем по идентификатору — порядок не зависит от порядка входа.
func Order(channels []domain.ContactChannel) []domain.ContactChannel {
	out := make([]domain.ContactChannel, 0, len(channels))
	for _, c := range channels {
		if c.Channel == domain.ChannelPush && c.Status == domain.StatusVerified {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b domain.ContactChannel) int {
		if d := Rank(a.PushProvider) - Rank(b.PushProvider); d != 0 {
			return d
		}
		if d := b.VerifiedAt.Compare(a.VerifiedAt); d != 0 {
			return d
		}
		return slices.Compare(a.ID[:], b.ID[:])
	})
	return out
}

// Select — канал первой доставки оповещения (selectionRule): первый в
// порядке Order; ok = false — подтверждённых push-каналов нет.
func Select(channels []domain.ContactChannel) (domain.ContactChannel, bool) {
	return Fallback(channels, nil)
}

// Fallback — канал, на который переключается доставка после отказа
// (fallbackRule): первый в порядке Order, по которому этому оповещению
// ещё ничего не ставилось (tried — каналы его записей журнала, включая
// отказавший). ok = false — резерва нет.
func Fallback(channels []domain.ContactChannel, tried map[uuid.UUID]bool) (domain.ContactChannel, bool) {
	for _, c := range Order(channels) {
		if !tried[c.ID] {
			return c, true
		}
	}
	return domain.ContactChannel{}, false
}
