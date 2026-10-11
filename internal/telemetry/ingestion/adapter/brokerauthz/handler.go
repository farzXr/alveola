// Package brokerauthz — авторизационный hook брокера MQTT (06-data-contracts.md,
// раздел 3.8: штатные состояния «отсекаются ACL и авторизационным hook
// брокера, до Kafka не доходят»; NFR-REL-2).
//
// EMQX спрашивает приложение о каждой публикации (источник авторизации
// type = http, первый в цепочке deploy/emqx/emqx.conf), и приложение
// отвечает по разрешению устройства — тем же validate.Validator, что
// конвейер приёма:
//
//   - устройство не привязано, заблокировано, организация приостановлена
//     или заблокирована — deny: брокер отвечает устройству 0x87 (Not
//     authorized), показание не доходит ни до конвейера, ни до очереди
//     неразобранных; счётчик отказов — метрика брокера
//     emqx_authorization_deny и alveola_ingestion_broker_authz_total;
//   - всё остальное — ignore: решение принимает следующий источник
//     (файловый ACL «только свои топики»). Неизвестное устройство тоже
//     ignore: его сообщение — признак ошибки провижининга и должно
//     дойти до очереди неразобранных (DEVICE_UNKNOWN, с подавлением
//     повторов).
//
// Hook отвечает только запретом, а не разрешением: разрешение — работа
// файлового ACL, и отказ hook (приложение недоступно, тайм-аут) брокер
// трактует как ignore. Это осознанное «открытие на конвейер», а не на
// хранилище: конвейер повторяет ту же проверку и отбрасывает штатный
// отказ сам (pipeline, resultRejected), так что недоступность hook не
// пропускает показания непривязанных устройств в хранилище.
package brokerauthz

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/app/validate"
)

// Path — путь hook на служебном слушателе приложения (http.ops_addr).
// Служебный слушатель не публикуется наружу: его достигают только
// Prometheus и брокер (NetworkPolicy чарта, networkPolicy.brokerHookFrom).
const Path = "/broker/authz"

// Ответы источника авторизации EMQX (поле result тела ответа).
const (
	ResultDeny   = "deny"
	ResultIgnore = "ignore"
)

// maxBody — предел тела запроса брокера: четыре коротких поля.
const maxBody = 4 << 10

// timeout — предел обработки запроса. У брокера свой предел
// (request_timeout в emqx.conf), по истечении которого он трактует
// ответ как ignore; собственный предел короче, чтобы запрос не
// продолжал занимать соединение пула после отказа брокера ждать.
const timeout = 900 * time.Millisecond

// request — тело запроса брокера: подстановки ${clientid}, ${username},
// ${topic}, ${action} (deploy/emqx/emqx.conf, authorization.sources[1].body).
type request struct {
	ClientID string `json:"clientid"`
	Username string `json:"username"`
	Topic    string `json:"topic"`
	Action   string `json:"action"`
}

type response struct {
	Result string `json:"result"`
}

// Handler — обработчик POST /broker/authz.
type Handler struct {
	validator *validate.Validator
	logger    *slog.Logger
	decisions metric.Int64Counter
}

// New собирает hook поверх проверки принадлежности конвейера приёма.
func New(v *validate.Validator, mp metric.MeterProvider, logger *slog.Logger) (*Handler, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	if logger == nil {
		logger = slog.Default()
	}
	decisions, err := mp.Meter("alveola/internal/telemetry/ingestion").Int64Counter("alveola_ingestion_broker_authz",
		metric.WithDescription("Решения авторизационного hook брокера о публикации показаний: deny, ignore"))
	if err != nil {
		return nil, err
	}
	return &Handler{validator: v, logger: logger, decisions: decisions}, nil
}

// ServeHTTP отвечает брокеру. Неразбираемый запрос — 400: брокер
// трактует его как ignore и пишет в свой журнал, то есть дефект
// конфигурации брокера виден, но приём не останавливает.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(w, "тело запроса брокера не разбирается", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	result, class := h.decide(ctx, req)
	h.decisions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("result", result),
		attribute.String("failure_class", string(class)),
	))
	w.Header().Set("Content-Type", "application/json")
	// Ошибка записи ответа — разрыв соединения брокером; решение он
	// примет сам (ignore).
	_ = json.NewEncoder(w).Encode(response{Result: result}) //nolint:errcheck // см. комментарий
}

// decide — решение о публикации. Класс отказа — для метрики.
func (h *Handler) decide(ctx context.Context, req request) (string, msgbus.FailureClass) {
	// Только публикация показаний в собственный топик: подписки,
	// признаки живости и чужие топики решает файловый ACL.
	if req.Action != "publish" || req.Topic != "devices/"+req.ClientID+"/telemetry" {
		return ResultIgnore, ""
	}
	id, err := uuid.Parse(req.ClientID)
	if err != nil {
		// Сообщение уйдёт в конвейер и в очередь неразобранных как
		// SCHEMA_INVALID (идентификатор в топике не UUID).
		return ResultIgnore, ""
	}
	res, err := h.validator.Validate(ctx, id)
	if err != nil {
		// Реестр недоступен: решает конвейер, у которого есть повтор
		// с отсрочкой (06, раздел 3.8: DOWNSTREAM_UNAVAILABLE — не DLQ).
		h.logger.WarnContext(ctx, "авторизация брокера: разрешение устройства недоступно",
			"device_id", id, "err", err)
		return ResultIgnore, msgbus.FailureDownstreamUnavailable
	}
	switch {
	case res.Valid:
		return ResultIgnore, ""
	case denied[res.Failure]:
		return ResultDeny, res.Failure
	default:
		return ResultIgnore, res.Failure
	}
}

// denied — штатные состояния, которые отсекает брокер (06, раздел 3.8):
// у устройства без привязки и у устройства приостановленной или
// заблокированной организации нет права публиковать. Перечень, а не
// switch: остальные классы общего перечня (в том числе добавленные
// позже) — не запрет.
var denied = map[msgbus.FailureClass]bool{
	msgbus.FailureDeviceUnbound:   true,
	msgbus.FailureDeviceBlocked:   true,
	msgbus.FailureTenantSuspended: true,
	msgbus.FailureTenantBlocked:   true,
}
