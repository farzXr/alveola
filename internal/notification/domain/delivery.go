package domain

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// Channel — канал доставки; значения — alveola.common.v1.Channel без
// префикса.
type Channel string

// Каналы.
const (
	ChannelEmail Channel = "EMAIL"
	ChannelPush  Channel = "PUSH"
	ChannelSMS   Channel = "SMS"
)

// Status — состояние записи журнала доставки; значения —
// alveola.notifications.v1.DeliveryStatus без префикса.
type Status string

// Состояния доставки (C4 L4 10d/12-delivery-log-writer.puml).
const (
	// StatusQueued — запись создана, письмо ещё не принято релеем (в том
	// числе после транзиентного отказа: попытка повторится).
	StatusQueued Status = "QUEUED"
	// StatusSent — релей (провайдер) принял сообщение.
	StatusSent Status = "SENT"
	// StatusDelivered — провайдер подтвердил доставку адресату (R0.8.3).
	StatusDelivered Status = "DELIVERED"
	// StatusFailed — окончательный отказ: повтор не поможет (адрес
	// отвергнут релеем).
	StatusFailed Status = "FAILED"
	// StatusSuppressed — подавлено по правилу (окно «Не беспокоить»,
	// FR-30; R0.8): отдельная запись, а не отсутствие записи.
	StatusSuppressed Status = "SUPPRESSED"
)

// SuppressionReason — причина подавления записи журнала; значения —
// alveola.notifications.v1.SuppressionReason без префикса (CHECK
// notification_deliveries_suppression_reason_check).
type SuppressionReason string

// Причины подавления, которые выставляет доставка R0.8.3: канал записи к
// моменту отправки не подтверждён либо отозван (10d/13: «Доставка идёт
// ТОЛЬКО на Verified»); с R1.3.9 — получатель вне области действия; с
// R1.6.4 — окно «Не беспокоить». Остальные (тариф, квота) — задачи,
// которые их вводят.
const (
	SuppressedChannelNotVerified SuppressionReason = "CHANNEL_NOT_VERIFIED"
	SuppressedChannelRevoked     SuppressionReason = "CHANNEL_REVOKED"
	// SuppressedOutOfScope — к моменту отправки получатель потерял доступ
	// к устройству тревоги (роль на площадке отозвана, устройство
	// перенесено; FR-58, R1.3.9).
	SuppressedOutOfScope SuppressionReason = "OUT_OF_SCOPE"
	// SuppressedAlertAcknowledged, SuppressedAlertResolved — доставка
	// отменена до отправки: тревога подтверждена либо закрыта (R0.8.4).
	SuppressedAlertAcknowledged SuppressionReason = "ALERT_ACKNOWLEDGED"
	SuppressedAlertResolved     SuppressionReason = "ALERT_RESOLVED"
	// SuppressedDNDWindow — некритическое оповещение пришлось на окно «Не
	// беспокоить» адресата (FR-30, R1.6.4).
	SuppressedDNDWindow SuppressionReason = "DND_WINDOW"
)

// AlertState — состояние тревоги в событии alerts.events
// (alveola.common.v1.AlertState без префикса): FIRING сообщает
// AlertTriggered, остальные — AlertStateChanged.
type AlertState string

// Состояния тревоги.
const (
	AlertFiring       AlertState = "FIRING"
	AlertAcknowledged AlertState = "ACKNOWLEDGED"
	AlertResolved     AlertState = "RESOLVED"
)

// AlertStateRef — смена состояния тревоги (AlertStateChanged): чем
// отменять незавершённые доставки (10d/01, lifecyclePolicy).
type AlertStateRef struct {
	AlertID  uuid.UUID
	TenantID uuid.UUID
	// Seq — номер события внутри тревоги (SeqGuard).
	Seq   int64
	State AlertState
}

// CancelReason — причина подавления доставок тревоги в состоянии s;
// ok = false — состояние доставок не отменяет.
func (s AlertState) CancelReason() (SuppressionReason, bool) {
	switch s {
	case AlertAcknowledged:
		return SuppressedAlertAcknowledged, true
	case AlertResolved:
		return SuppressedAlertResolved, true
	case AlertFiring:
		return "", false
	default:
		return "", false
	}
}

// Final сообщает, что по записи больше ничего не отправляется: повторная
// доставка события второго письма не даёт.
func (s Status) Final() bool {
	switch s {
	case StatusSent, StatusDelivered, StatusFailed, StatusSuppressed:
		return true
	case StatusQueued:
		return false
	default:
		return false
	}
}

// AlertKind, Severity, Metric — значения перечислений тела события
// тревоги (alveola.common.v1 без префикса) в том виде, в каком их
// публикует Monitoring & Rules.
type (
	AlertKind string
	Severity  string
	Metric    string
)

// Виды тревог.
const (
	AlertKindThresholdBreach AlertKind = "THRESHOLD_BREACH"
	AlertKindDeviceOffline   AlertKind = "DEVICE_OFFLINE"
)

// Критичности.
const (
	SeverityInfo     Severity = "INFO"
	SeverityWarning  Severity = "WARNING"
	SeverityCritical Severity = "CRITICAL"
)

// Метрики.
const (
	MetricCO2PPM       Metric = "CO2_PPM"
	MetricTemperatureC Metric = "TEMPERATURE_C"
	MetricHumidityPct  Metric = "HUMIDITY_PCT"
	MetricAQI          Metric = "AQI"
)

// OfflineReason — причина тревоги о потере связи (AlertTriggered.offline_reason,
// R1.2.5).
type OfflineReason string

// OfflineNotReturned — устройство отключилось штатно (перезагрузка,
// обновление прошивки) и не вернулось к сроку; иначе — HEARTBEAT_TIMEOUT.
const OfflineNotReturned OfflineReason = "NOT_RETURNED_AFTER_MAINTENANCE"

// AlertRef — тревога, о которой оповещают (C4 L4 10d/01, AlertRef).
// alert_id приходит на вход и здесь не создаётся (FR-22c).
type AlertRef struct {
	AlertID  uuid.UUID
	TenantID uuid.UUID
	DeviceID uuid.UUID
	// SiteID — площадка на момент срабатывания; uuid.Nil — устройство
	// нераспределено.
	SiteID   uuid.UUID
	Kind     AlertKind
	Severity Severity
	// Metric, Value, Threshold — снимки на момент срабатывания; у тревоги
	// без правила (потеря связи) Metric пуст.
	Metric    Metric
	Value     float64
	Threshold float64
	// OfflineReason — причина тревоги о потере связи; пусто у тревоги по
	// правилу.
	OfflineReason OfflineReason
	TriggeredAt   time.Time
	// RepeatIndex — 0 — первичное оповещение, >0 — напоминание.
	RepeatIndex int32
	// Seq — номер события внутри тревоги (SeqGuard, R0.8.4).
	Seq int64
}

// Key — ключ идемпотентности доставки.
func (a AlertRef) Key() DispatchKey {
	return DispatchKey{AlertID: a.AlertID, RepeatIndex: a.RepeatIndex}
}

// DispatchKey — ключ идемпотентности доставки: пара «тревога и номер
// повтора» (10d/01). Не ключ подавления тревог (dedup_key): тот
// постоянен на всё время жизни тревоги, и второе напоминание считалось
// бы дубликатом первого (FR-29 не выполнялся бы).
type DispatchKey struct {
	AlertID     uuid.UUID
	RepeatIndex int32
}

// Delivery — запись журнала доставки (строка
// notifications.notification_deliveries; 10d/12, DeliveryRecord).
type Delivery struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	SiteID   uuid.UUID // uuid.Nil — нераспределено
	AlertID  uuid.UUID // uuid.Nil — системное уведомление
	// UserID — адресат-пользователь; uuid.Nil — адресат не пользователь
	// (приглашённый по адресу; адрес из конфигурации скелета в записях до
	// R0.8.3).
	UserID uuid.UUID
	// ChannelID — контактный канал адресата (R0.8.3); uuid.Nil — адрес не
	// из контактных каналов (системное уведомление, записи скелета).
	ChannelID uuid.UUID
	Channel   Channel
	// PushProvider — снимок провайдера push канала на момент постановки
	// записи (R2.7.3, G2-36): канал позже бывает отозван, а журнал
	// показывает, через кого ушло оповещение. Пусто — не push либо запись
	// до R2.7.3.
	PushProvider PushProvider
	Status       Status
	// SuppressionReason — причина подавления при StatusSuppressed.
	SuppressionReason SuppressionReason
	// AddressMasked — адрес по маске (MaskEmail): адрес целиком в журнал
	// не пишется.
	AddressMasked     string
	ProviderMessageID string
	// FailureReason — причина последнего отказа без персональных данных
	// (код ответа релея, класс сетевой ошибки).
	FailureReason string
	Attempt       int32
	RepeatIndex   int32
	SentAt        time.Time // нулевое — не отправлено
	DeliveredAt   time.Time // нулевое — доставка не подтверждена
}

// NewAlertDelivery — новая запись журнала: оповещение о тревоге a
// пользователю userID по его контактному каналу c, ещё не отправленное.
// Маска адреса и провайдер push — из канала: журнал не требует
// расшифровки (06, раздел 4.1).
func NewAlertDelivery(id uuid.UUID, a AlertRef, userID uuid.UUID, c ContactChannel) Delivery {
	return Delivery{
		ID:            id,
		TenantID:      a.TenantID,
		SiteID:        a.SiteID,
		AlertID:       a.AlertID,
		UserID:        userID,
		ChannelID:     c.ID,
		Channel:       c.Channel,
		PushProvider:  c.PushProvider,
		Status:        StatusQueued,
		AddressMasked: c.MaskedAddress,
		RepeatIndex:   a.RepeatIndex,
	}
}

// Suppress отмечает, что сообщение не отправляется по правилу reason:
// отдельная запись с причиной, а не отсутствие записи (10d/12,
// suppressedRule).
func (d *Delivery) Suppress(reason SuppressionReason) {
	d.Status = StatusSuppressed
	d.SuppressionReason = reason
	d.FailureReason = ""
}

// Sent отмечает, что сообщение принято релеем в момент at под
// идентификатором providerMessageID.
func (d *Delivery) Sent(at time.Time, providerMessageID string) {
	d.Attempt++
	d.Status = StatusSent
	d.SentAt = at
	d.ProviderMessageID = providerMessageID
	d.FailureReason = ""
}

// AttemptFailed отмечает отказ попытки. permanent — повтор не поможет, и
// запись становится окончательной (StatusFailed); иначе она остаётся в
// очереди и попытка повторится.
func (d *Delivery) AttemptFailed(reason string, permanent bool) {
	d.Attempt++
	d.FailureReason = reason
	if permanent {
		d.Status = StatusFailed
	}
}

// MaskEmail — адрес электронной почты по маске для журнала и интерфейса:
// первый символ локальной части, «***» и домен целиком
// («a***@example.com», NotificationDelivery.maskedAddress в OpenAPI).
// Домен оставлен: по нему администратор отличает рабочий адрес от
// личного, а перебор адресов по домену и одной букве не сужается.
func MaskEmail(address string) string {
	local, domain, ok := strings.Cut(address, "@")
	if !ok || local == "" {
		return "***"
	}
	first := []rune(local)[0]
	return string(first) + "***@" + domain
}
