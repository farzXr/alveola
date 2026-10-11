package email

import (
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

func co2Alert() domain.AlertRef {
	return domain.AlertRef{
		AlertID:     uuid.MustParse("0199a6e2-0000-7000-8000-000000000001"),
		TenantID:    uuid.New(),
		DeviceID:    uuid.MustParse("0199a6e2-0000-7000-8000-0000000000d1"),
		Kind:        domain.AlertKindThresholdBreach,
		Severity:    domain.SeverityWarning,
		Metric:      domain.MetricCO2PPM,
		Value:       1200,
		Threshold:   1000,
		TriggeredAt: time.Date(2026, 10, 3, 9, 30, 5, 0, time.UTC),
	}
}

// Шаблоны разбираются при старте, и у каждого вида есть тема и текст.
func TestParseTemplates(t *testing.T) {
	t.Parallel()
	set, err := ParseTemplates()
	require.NoError(t, err)
	for _, k := range kinds {
		assert.NotNil(t, set.t.Lookup(string(k)+".subject"), k)
		assert.NotNil(t, set.t.Lookup(string(k)+".text"), k)
	}
}

func TestRender_AlertTriggered(t *testing.T) {
	t.Parallel()
	set, err := ParseTemplates()
	require.NoError(t, err)
	subject, text, err := set.Render(KindAlertTriggered, newAlertData(co2Alert(), "https://app.alveola.ru/"))
	require.NoError(t, err)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", subject)
	for _, want := range []string{
		"Сработала тревога.",
		"Тревога:      превышение порога",
		"Показатель:   CO₂",
		"Значение:     1200 ppm",
		"Порог:        1000 ppm",
		"Устройство:   0199a6e2-0000-7000-8000-0000000000d1",
		"Площадка:     не распределено по площадкам",
		"Время:        03.10.2026 09:30:05 UTC",
		"Номер тревоги: 0199a6e2-0000-7000-8000-000000000001",
		"https://app.alveola.ru/alerts",
	} {
		assert.Contains(t, text, want)
	}
}

func TestRender_RepeatAndOffline(t *testing.T) {
	t.Parallel()
	set, err := ParseTemplates()
	require.NoError(t, err)

	a := co2Alert()
	a.RepeatIndex = 2
	a.Metric, a.Value, a.Threshold = domain.MetricTemperatureC, 27.5, 26
	subject, text, err := set.Render(KindAlertRepeat, newAlertData(a, "http://localhost:8000"))
	require.NoError(t, err)
	assert.Equal(t, "[Alveola] Напоминание (2): Температура 27,5 °C — порог 26 °C", subject)
	assert.Contains(t, text, "Напоминание № 2.")

	off := domain.AlertRef{AlertID: uuid.New(), DeviceID: uuid.New(), SiteID: uuid.New(),
		Kind: domain.AlertKindDeviceOffline, Severity: domain.SeverityCritical, TriggeredAt: time.Now()}
	subject, text, err = set.Render(KindAlertTriggered, newAlertData(off, "http://localhost:8000"))
	require.NoError(t, err)
	assert.Equal(t, "[Alveola] Критическая тревога: потеря связи с устройством", subject)
	assert.NotContains(t, text, "Показатель:", "у тревоги без правила нет метрики")
	assert.Contains(t, text, "Площадка:     "+off.SiteID.String())

	// R1.2.5: штатно отключившееся устройство не вернулось — тема говорит
	// об этом, а не о «потере связи».
	off.OfflineReason = domain.OfflineNotReturned
	subject, _, err = set.Render(KindAlertTriggered, newAlertData(off, "http://localhost:8000"))
	require.NoError(t, err)
	assert.Equal(t, "[Alveola] Критическая тревога: устройство не вернулось после перезагрузки или обновления", subject)
}

// Значение из float32 показания печатается с одним знаком: 1367.6 в
// float32 — это 1367.5999755859375 в float64.
func TestNumber(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "1367,6", number(float64(float32(1367.6))))
	assert.Equal(t, "1000", number(1000))
	assert.Equal(t, "22,5", number(22.5))
	assert.Equal(t, "-3,2", number(-3.21))
}

func TestMessageID(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("0199a6e2-0000-7000-8000-0000000000aa")
	assert.Equal(t, "<0199a6e2-0000-7000-8000-0000000000aa@alveola.ru>", MessageID(id, "noreply@alveola.ru"))
	assert.Equal(t, "<0199a6e2-0000-7000-8000-0000000000aa@alveola>", MessageID(id, "noreply"))
}

// Письмо разбирается стандартным разборщиком: тема декодируется в
// исходную кириллицу, текст — из quoted-printable, перевод строки в
// заголовке отвергается.
func TestSMTPRelay_Compose(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	r, err := NewSMTPRelay(config.SMTP{Addr: "mail:25", From: "noreply@alveola.local"}, clock.NewFake(at))
	require.NoError(t, err)
	raw, err := r.compose(Message{
		To: "ops@example.com", Subject: "[Alveola] Предупреждение: CO₂ 1200 ppm",
		TextBody: "Строка 1\nСтрока 2 — длинная " + strings.Repeat("ж", 80) + "\n",
		Headers:  map[string]string{"Message-ID": "<1@alveola.local>"},
	})
	require.NoError(t, err)

	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	require.NoError(t, err)
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	require.NoError(t, err)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm", subject)
	assert.Equal(t, "<1@alveola.local>", msg.Header.Get("Message-ID"))
	assert.Equal(t, "noreply@alveola.local", msg.Header.Get("From"))
	assert.Equal(t, "auto-generated", msg.Header.Get("Auto-Submitted"))
	date, err := msg.Header.Date()
	require.NoError(t, err)
	assert.True(t, at.Equal(date))
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	require.NoError(t, err)
	assert.Equal(t, "Строка 1\r\nСтрока 2 — длинная "+strings.Repeat("ж", 80)+"\r\n", string(body))
	for _, line := range strings.Split(string(raw), "\r\n") {
		assert.LessOrEqual(t, len(line), 998, "RFC 5322: строка не длиннее 998 байт")
	}

	_, err = r.compose(Message{To: "a@b.c\r\nBcc: x@evil", Subject: "s", Headers: map[string]string{}})
	require.Error(t, err, "внедрение заголовка")
}

func TestClassify(t *testing.T) {
	t.Parallel()
	var se *delivery.SendError
	require.ErrorAs(t, classify(&textproto.Error{Code: 550, Msg: "5.1.1 <ops@example.com>: unknown"}), &se)
	assert.Equal(t, "SMTP 550", se.Reason)
	assert.True(t, se.Permanent, "5xx — окончательный отказ")
	assert.NotContains(t, se.Reason, "ops@example.com", "адрес в причину не попадает")

	require.ErrorAs(t, classify(&textproto.Error{Code: 451, Msg: "try later"}), &se)
	assert.False(t, se.Permanent)

	require.ErrorAs(t, classify(errors.New("connection refused")), &se)
	assert.Equal(t, "соединение с релеем", se.Reason)
	assert.False(t, se.Permanent)
}
