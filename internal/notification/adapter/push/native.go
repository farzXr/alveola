package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
)

// Токены приложения (R2.7.3; FR-27a, US-606): адрес канала push
// мобильного приложения — токен устройства, выданный провайдером
// (RuStore Push, FCM) экземпляру приложения. Токен — псевдонимный
// идентификатор экземпляра: в нём нет ни адреса, ни имени, ни
// организации (08, раздел 5.7, мера минимизации 1).
//
// Сообщения провайдерам мобильных push несут только тип, идентификатор
// тревоги и номер напоминания в данных и нейтральный текст уведомления
// (мера 2; TC-NFR-COMPL2-02): в отличие от Web Push посредник видит их
// открытыми, поэтому и текст, и данные одинаковы для всех тревог.

// maxTokenLen — предел длины токена: токены RuStore Push и FCM — сотни
// символов; длиннее — не токен.
const maxTokenLen = 4096

// maxResponseLen — сколько ответа провайдера читается для разбора
// ошибки: тело ответа об ошибке — короткий JSON.
const maxResponseLen = 64 << 10

// Тексты уведомления о тревоге: одинаковы у всех провайдеров и не
// зависят от тревоги (NFR-COMPL-2).
const (
	alertTitle      = "Alveola"
	alertBody       = "Сработала тревога. Откройте Alveola, чтобы посмотреть подробности."
	alertRepeatBody = "Тревога всё ещё не подтверждена. Откройте Alveola."
	// AndroidChannelID — канал уведомлений Android, который создаёт
	// приложение (apps/mobile, канал «Тревоги»): без него Android 8+
	// показывает уведомление в канале по умолчанию.
	AndroidChannelID = "alerts"
)

// NormalizeToken — токен приложения в канонической форме: без пробелов по
// краям, от 1 до 4096 видимых символов ASCII. Формат провайдера не
// разбирается: провайдер канала берётся из поля pushProvider, а не из
// вида токена (10d/05), и смена формата у провайдера не ломает проверку.
func NormalizeToken(address string) (string, error) {
	t := strings.TrimSpace(address)
	if t == "" || len(t) > maxTokenLen {
		return "", errors.New("токен устройства пуст или длиннее допустимого")
	}
	for i := range len(t) {
		if t[i] < 0x21 || t[i] > 0x7e {
			return "", errors.New("токен устройства содержит недопустимые символы")
		}
	}
	return t, nil
}

// MaskToken — токен по маске: название провайдера и последние четыре
// символа — по ним пользователь отличает два своих устройства, сам
// токен не раскрывается.
func MaskToken(label, token string) string {
	if len(token) <= 8 {
		return label + " ***"
	}
	return label + " …" + token[len(token)-4:]
}

// alertData — данные сообщения о тревоге (строки: у RuStore Push и FCM
// значения данных — только строки). Читает их приложение (apps/mobile,
// переход к тревоге по нажатию).
func alertData(t delivery.Task) map[string]string {
	return map[string]string{
		"type":        TypeAlert,
		"alertId":     t.Alert.AlertID.String(),
		"repeatIndex": strconv.Itoa(int(t.Alert.RepeatIndex)),
	}
}

// alertText — текст уведомления о тревоге: напоминание отличается от
// первичного оповещения, сама тревога — нет.
func alertText(t delivery.Task) string {
	if t.Alert.RepeatIndex > 0 {
		return alertRepeatBody
	}
	return alertBody
}

// codeData — данные сообщения с кодом подтверждения канала: приложение
// получает его, пока открыт экран подключения, и само вызывает
// verifyContactChannel (10d/13, ownershipRule — токен рабочий и
// принадлежит этому экземпляру приложения). Уведомления у сообщения нет:
// код — не повод показывать что-либо в шторке.
func codeData(c domain.ContactChannel, code string) map[string]string {
	return map[string]string{"type": TypeChannelVerification, "channelId": c.ID.String(), "code": code}
}

// providerError — разобранный отказ провайдера: HTTP-статус, статус
// google.rpc (RuStore Push и FCM отвечают одним форматом
// {"error":{"code","message","status","details"}}) и код ошибки FCM из
// details (FcmError.errorCode).
type providerError struct {
	HTTP    int
	Status  string
	FCMCode string
}

// postJSON отправляет body провайдеру по адресу url с токеном bearer.
// Возвращает тело успешного ответа; отказ — providerError внутри
// *delivery.SendError с причиной reason без персональных данных; сетевые
// ошибки — транзиентные.
func postJSON(ctx context.Context, client *http.Client, url, bearer string, body any,
	label string) ([]byte, *providerError, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, &delivery.SendError{Reason: "формирование " + label, Permanent: true, Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, &delivery.SendError{Reason: "запрос к " + label, Permanent: true, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) {
			return nil, nil, &delivery.SendError{Reason: "соединение с " + label, Err: err}
		}
		return nil, nil, &delivery.SendError{Reason: "запрос к " + label, Err: err}
	}
	defer resp.Body.Close() //nolint:errcheck // тело ответа только вычитывается
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseLen))
	if err != nil {
		return nil, nil, &delivery.SendError{Reason: "ответ " + label, Err: err}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return data, nil, nil
	}
	pe := &providerError{HTTP: resp.StatusCode}
	var parsed struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &parsed) == nil {
		pe.Status = parsed.Error.Status
		for _, d := range parsed.Error.Details {
			if d.ErrorCode != "" {
				pe.FCMCode = d.ErrorCode
			}
		}
	}
	return nil, pe, nil
}

// reason — причина для failure_reason журнала: провайдер, HTTP-статус и
// статус ошибки провайдера — без текста ответа (он бывает с токеном).
func (e *providerError) reason(label string) string {
	r := label + " " + strconv.Itoa(e.HTTP)
	switch {
	case e.FCMCode != "":
		r += " " + e.FCMCode
	case e.Status != "":
		r += " " + e.Status
	}
	return r
}

// transient — отказ временный: повтор по лестнице поможет (перегрузка,
// внутренняя ошибка провайдера).
func (e *providerError) transient() bool {
	return e.HTTP == http.StatusTooManyRequests || e.HTTP >= 500
}

// sendError — отказ e как *delivery.SendError: gone — токен
// недействителен (канал отзывается, повтор не нужен); transient —
// повтор; остальное — окончательный отказ (запрос отвергнут: повтор того
// же запроса даст тот же ответ).
func (e *providerError) sendError(label string, gone bool) error {
	err := fmt.Errorf("%s отказал: HTTP %d %s%s", label, e.HTTP, e.Status, e.FCMCode)
	switch {
	case gone:
		return &delivery.SendError{Reason: e.reason(label), Permanent: true, ChannelGone: true, Err: err}
	case e.transient():
		return &delivery.SendError{Reason: e.reason(label), Err: err}
	default:
		return &delivery.SendError{Reason: e.reason(label), Permanent: true, Err: err}
	}
}

// newHTTPClient — клиент запросов к провайдеру: с пределом времени и без
// перехода по перенаправлениям (адрес провайдера задан конфигурацией).
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
