// Package email — канал доставки «электронная почта» (C4 L4
// 10d/08-email-adapter.puml): шаблоны писем и транспорт SMTP.
//
// Email — базовый и достаточный канал BR-12: гарантию NFR-PERF-2 на
// релизах до R3 несёт только он (SMS нет до R3, решение Р-6).
package email

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"math"
	"strconv"
	"strings"
	"text/template"

	"github.com/google/uuid"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
)

// Message — письмо (10d/08, Message). HTMLBody появится вместе с
// HTML-шаблонами (R0.8.3); до этого письмо — один текстовый раздел.
type Message struct {
	To       string
	Subject  string
	TextBody string
	// Headers — дополнительные заголовки: Message-ID, позже
	// List-Unsubscribe.
	Headers map[string]string
}

// Transport — отправка готового письма (10d/08): SMTP-релей или API
// провайдера. Возвращает идентификатор сообщения у провайдера.
type Transport interface {
	Send(ctx context.Context, m Message) (string, error)
}

// TemplateKind — вид письма (10d/08, TemplateKind). Значение — префикс
// имён блоков шаблона: <вид>.subject и <вид>.text.
type TemplateKind string

// Виды писем. Остальные из 10d/08 (DeviceOffline, ChannelVerification)
// добавляют задачи, которые их отправляют.
const (
	KindAlertTriggered TemplateKind = "alert_triggered"
	KindAlertRepeat    TemplateKind = "alert_repeat"
	// KindInvitation — письмо-приглашение (10d/08, InvitationSent; R0.4.7).
	KindInvitation TemplateKind = "invitation"
	// KindQuotaWarning — 80 % предела тарифа (10d/08, QuotaWarning; R1.6.5).
	KindQuotaWarning TemplateKind = "quota_warning"
)

// kinds — виды, шаблоны которых обязаны присутствовать в наборе.
var kinds = []TemplateKind{KindAlertTriggered, KindAlertRepeat, KindInvitation, KindQuotaWarning}

//go:embed templates/*.tmpl
var templatesFS embed.FS

// TemplateSet — разобранные шаблоны писем. Шаблоны разбираются и
// проверяются при старте: ошибка шаблона — отказ запуска процесса, а не
// отказ доставки первого критического оповещения в момент инцидента
// (10d/08, примечание к TemplateSet).
type TemplateSet struct {
	t *template.Template
}

// ParseTemplates разбирает встроенные шаблоны и проверяет, что для
// каждого вида есть тема и текст.
func ParseTemplates() (*TemplateSet, error) {
	t, err := template.New("email").Option("missingkey=error").ParseFS(templatesFS, "templates/*.tmpl")
	if err != nil {
		return nil, fmt.Errorf("email: разбор шаблонов: %w", err)
	}
	for _, k := range kinds {
		for _, part := range []string{"subject", "text"} {
			if t.Lookup(string(k)+"."+part) == nil {
				return nil, fmt.Errorf("email: нет шаблона %s.%s", k, part)
			}
		}
	}
	return &TemplateSet{t: t}, nil
}

// Render заполняет шаблон вида kind данными data.
func (s *TemplateSet) Render(kind TemplateKind, data any) (subject, text string, err error) {
	var buf bytes.Buffer
	if err := s.t.ExecuteTemplate(&buf, string(kind)+".subject", data); err != nil {
		return "", "", fmt.Errorf("email: тема письма %s: %w", kind, err)
	}
	// Тема — одна строка: перевод строки в ней разорвал бы заголовок.
	subject = strings.Join(strings.Fields(buf.String()), " ")
	buf.Reset()
	if err := s.t.ExecuteTemplate(&buf, string(kind)+".text", data); err != nil {
		return "", "", fmt.Errorf("email: текст письма %s: %w", kind, err)
	}
	return subject, buf.String() + "\n", nil
}

// Config — параметры адаптера.
type Config struct {
	// From — адрес отправителя; его домен — правая часть Message-ID.
	From string
	// BaseURL — внешний адрес платформы (http.public_base_url): ссылка из
	// письма ведёт на экран веб-клиента (тревог, приёма приглашения).
	BaseURL string
}

// Adapter — канал email. Реализует delivery.Sender.
type Adapter struct {
	transport Transport
	tmpl      *TemplateSet
	cfg       Config
}

var (
	_ delivery.Sender = (*Adapter)(nil)
	_ system.Sender   = (*Adapter)(nil)
)

// New собирает адаптер.
func New(transport Transport, tmpl *TemplateSet, cfg Config) *Adapter {
	return &Adapter{transport: transport, tmpl: tmpl, cfg: cfg}
}

// Send формирует письмо по тревоге задания и отправляет его.
func (a *Adapter) Send(ctx context.Context, task delivery.Task) (delivery.Receipt, error) {
	kind := KindAlertTriggered
	if task.Alert.RepeatIndex > 0 {
		kind = KindAlertRepeat
	}
	subject, text, err := a.tmpl.Render(kind, newAlertData(task.Alert, a.cfg.BaseURL))
	if err != nil {
		return delivery.Receipt{}, &delivery.SendError{Reason: "шаблон письма", Permanent: true, Err: err}
	}
	msgID := MessageID(task.DeliveryID, a.cfg.From)
	return a.send(ctx, task.To, subject, text, msgID)
}

// SendSystem формирует системное уведомление задания по его шаблону и
// отправляет его (system.Sender).
func (a *Adapter) SendSystem(ctx context.Context, task system.Task) (delivery.Receipt, error) {
	n := task.Notification
	var (
		kind TemplateKind
		data any
	)
	switch n.Template {
	case domain.TemplateInvitation:
		kind, data = KindInvitation, newInvitationData(n, a.cfg.BaseURL)
	case domain.TemplateQuotaWarning:
		kind, data = KindQuotaWarning, newQuotaData(n, a.cfg.BaseURL)
	default:
		return delivery.Receipt{}, &delivery.SendError{Reason: "шаблон письма", Permanent: true,
			Err: fmt.Errorf("email: нет шаблона системного уведомления %q", n.Template)}
	}
	subject, text, err := a.tmpl.Render(kind, data)
	if err != nil {
		return delivery.Receipt{}, &delivery.SendError{Reason: "шаблон письма", Permanent: true, Err: err}
	}
	return a.send(ctx, n.Address, subject, text, MessageID(task.DeliveryID, a.cfg.From))
}

// send отправляет готовое письмо с идентификатором msgID.
func (a *Adapter) send(ctx context.Context, to, subject, text, msgID string) (delivery.Receipt, error) {
	id, err := a.transport.Send(ctx, Message{
		To:       to,
		Subject:  subject,
		TextBody: text,
		Headers:  map[string]string{"Message-ID": msgID},
	})
	if err != nil {
		return delivery.Receipt{}, err
	}
	if id == "" {
		id = msgID
	}
	return delivery.Receipt{ProviderMessageID: id}, nil
}

// MessageID — идентификатор письма по записи журнала: одинаков при
// повторной отправке той же доставки, поэтому почтовый клиент
// распознаёт повтор (RFC 5322, раздел 3.6.4).
func MessageID(deliveryID uuid.UUID, from string) string {
	host := "alveola"
	if _, domain, ok := strings.Cut(from, "@"); ok && domain != "" {
		host = domain
	}
	return "<" + deliveryID.String() + "@" + host + ">"
}

// alertData — данные шаблонов тревоги: значения уже переведены в
// подписи на русском.
type alertData struct {
	AlertID     string
	DeviceID    string
	Site        string
	Kind        string
	Severity    string
	HasMetric   bool
	Metric      string
	Unit        string
	Value       string
	Threshold   string
	TriggeredAt string
	RepeatIndex int32
	Link        string
}

func newAlertData(a domain.AlertRef, baseURL string) alertData {
	d := alertData{
		AlertID:     a.AlertID.String(),
		DeviceID:    a.DeviceID.String(),
		Site:        "не распределено по площадкам",
		Kind:        kindLabel(a),
		Severity:    severityLabel(a.Severity),
		TriggeredAt: a.TriggeredAt.UTC().Format("02.01.2006 15:04:05") + " UTC",
		RepeatIndex: a.RepeatIndex,
		// Экран тревог веб-клиента (apps/web/src/paths.ts, PATHS.alerts).
		Link: strings.TrimSuffix(baseURL, "/") + "/alerts",
	}
	if a.SiteID != uuid.Nil {
		d.Site = a.SiteID.String()
	}
	if a.Metric != "" {
		d.HasMetric = true
		d.Metric, d.Unit = metricLabel(a.Metric)
		d.Value, d.Threshold = number(a.Value), number(a.Threshold)
	}
	return d
}

// invitationData — данные шаблона приглашения.
type invitationData struct {
	Organization string
	Role         string
	ExpiresAt    string
	Link         string
}

// InvitationPath — экран приёма приглашения веб-клиента: ссылка из письма
// ведёт на него, а он, после входа, вызывает
// POST /api/v1/invitations/{token}/accept (экран — R0.9.6).
const InvitationPath = "/invitations/"

func newInvitationData(n domain.SystemNotification, baseURL string) invitationData {
	return invitationData{
		Organization: n.OrganizationName,
		Role:         roleLabel(n.Role),
		ExpiresAt:    n.ExpiresAt.UTC().Format("02.01.2006 15:04") + " UTC",
		Link:         strings.TrimSuffix(baseURL, "/") + InvitationPath + n.Secret,
	}
}

// quotaData — данные шаблона QUOTA_WARNING.
type quotaData struct {
	Organization string
	Resource     string
	Current      int32
	Limit        int32
	Percent      int64
	Device       string
	Link         string
}

// UsagePath — экран использования пределов тарифа и подписки
// веб-клиента (apps/web/src/paths.ts, PATHS.organization).
const UsagePath = "/organization"

func newQuotaData(n domain.SystemNotification, baseURL string) quotaData {
	d := quotaData{
		Organization: n.OrganizationName, Resource: quotaResourceLabel(n.Resource), Current: n.Current, Limit: n.Limit,
		Link: strings.TrimSuffix(baseURL, "/") + UsagePath,
	}
	if n.Limit > 0 {
		d.Percent = int64(n.Current) * 100 / int64(n.Limit)
	}
	if n.DeviceID != uuid.Nil {
		d.Device = n.DeviceID.String()
	}
	return d
}

// quotaResourceLabel — ресурс предела по-русски.
func quotaResourceLabel(r string) string {
	switch r {
	case "devices":
		return "устройства"
	case "rules":
		return "правила на устройство"
	case "users":
		return "пользователи"
	default:
		return r
	}
}

// roleLabel — роль организации по-русски (SA/10-role-policy.md).
func roleLabel(role string) string {
	switch role {
	case "OWNER":
		return "Владелец"
	case "ADMIN":
		return "Администратор организации"
	case "OPERATOR":
		return "Дежурный"
	case "VIEWER":
		return "Наблюдатель"
	default:
		return role
	}
}

// number — число по русской записи: один знак после запятой (точность
// показаний: датчик даёт CO₂ целым, температуру и влажность — до
// десятых), десятичная запятая, без лишних нулей. Округление обязательно:
// значения приходят из float32 показания, и 1367,6 без него печатается
// как 1367,5999755859375.
func number(v float64) string {
	return strings.Replace(strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64), ".", ",", 1)
}

// metricLabel — подпись метрики и единица измерения с пробелом перед ней
// (у индекса единицы нет).
func metricLabel(m domain.Metric) (label, unit string) {
	switch m {
	case domain.MetricCO2PPM:
		return "CO₂", " ppm"
	case domain.MetricTemperatureC:
		return "Температура", " °C"
	case domain.MetricHumidityPct:
		return "Влажность", " %"
	case domain.MetricAQI:
		return "Индекс качества воздуха", ""
	default:
		return string(m), ""
	}
}

func severityLabel(s domain.Severity) string {
	switch s {
	case domain.SeverityInfo:
		return "Информация"
	case domain.SeverityWarning:
		return "Предупреждение"
	case domain.SeverityCritical:
		return "Критическая тревога"
	default:
		return string(s)
	}
}

func kindLabel(a domain.AlertRef) string {
	switch a.Kind {
	case domain.AlertKindThresholdBreach:
		return "превышение порога"
	case domain.AlertKindDeviceOffline:
		if a.OfflineReason == domain.OfflineNotReturned {
			// R1.2.5: штатно отключившееся устройство не вернулось.
			return "устройство не вернулось после перезагрузки или обновления"
		}
		return "потеря связи с устройством"
	default:
		return string(a.Kind)
	}
}
