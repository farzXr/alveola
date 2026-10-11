package authn

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"alveola/internal/platform/apperr"
)

// ACRMFA — уровень аутентификации «пройден второй фактор». Значение
// назначает политика Keycloak (сопоставление уровней acr.loa.map в
// области, R0.4.1): поток входа со вторым фактором выпускает токен с
// acr = "mfa".
const ACRMFA = "mfa"

// StepUpPolicy — требование подтверждения вторым фактором (FR-2a, FR-4;
// C4 L4 10g/06-mfa-claim-verifier.puml; identity.proto, VerifyStepUp).
type StepUpPolicy struct {
	// ACR — требуемый уровень аутентификации.
	ACR string
	// AMR — методы, которые все должны присутствовать в amr, если уровень
	// не совпал (identity.proto: «amr обязан содержать и pwd, и otp»).
	AMR []string
	// MaxAge — предельная давность аутентификации; 0 — без ограничения.
	MaxAge time.Duration
}

// StaffPolicy — операции сотрудников платформы и операции с
// необратимыми последствиями (удаление данных организации, смена
// владельца): второй фактор не старше 15 минут (10g/06, authAgeCheck).
var StaffPolicy = StepUpPolicy{ACR: ACRMFA, AMR: []string{"pwd", "otp"}, MaxAge: 15 * time.Minute}

// StepUpChallenge — параметры повторной аутентификации (RFC 9470).
// Клиенту возвращается не отказ в доступе, а то, с какими параметрами
// войти снова (FR-2a).
type StepUpChallenge struct {
	// ACRValues — требуемый уровень (параметр acr_values запроса
	// авторизации).
	ACRValues string
	// MaxAge — предельная давность (параметр max_age).
	MaxAge time.Duration
	// reason — для журнала: чего не хватило. Клиенту не выводится.
	reason string
}

func (c *StepUpChallenge) Error() string {
	return "authn: требуется подтверждение вторым фактором: " + c.reason
}

// WWWAuthenticate — значение заголовка ответа 401 по RFC 9470. Текст
// error_description — латиницей: значения заголовков HTTP ограничены
// ASCII; текст для человека — в теле ответа.
func (c *StepUpChallenge) WWWAuthenticate() string {
	v := `Bearer error="insufficient_user_authentication", error_description="A different authentication level is required"`
	if c.ACRValues != "" {
		v += `, acr_values="` + c.ACRValues + `"`
	}
	if c.MaxAge > 0 {
		v += `, max_age=` + strconv.FormatInt(int64(c.MaxAge/time.Second), 10)
	}
	return v
}

// ChallengeOf возвращает параметры повторной аутентификации из ошибки
// Check (для заголовка WWW-Authenticate и тела ответа Gateway).
func ChallengeOf(err error) (*StepUpChallenge, bool) {
	var c *StepUpChallenge
	if errors.As(err, &c) {
		return c, true
	}
	return nil, false
}

// Check проверяет, что субъект подтвердил второй фактор по политике, к
// моменту now. Нарушение — ошибка вида apperr.StepUpRequired (401) с
// *StepUpChallenge в цепочке.
//
// Второй фактор подтверждён, если acr равен требуемому уровню ЛИБО amr
// содержит все требуемые методы (FR-2a: «по утверждениям acr либо amr»).
// Давность проверяется только после уровня: токен без второго фактора
// тоже содержит auth_time, и «свежий» токен без второго фактора иначе
// прошёл бы проверку (10g/06). Отсутствующий auth_time при MaxAge > 0 —
// не подтверждение.
func (p StepUpPolicy) Check(pr Principal, now time.Time) error {
	challenge := func(reason string) error {
		return apperr.Wrap(apperr.StepUpRequired, &StepUpChallenge{ACRValues: p.ACR, MaxAge: p.MaxAge, reason: reason})
	}
	confirmed := (p.ACR != "" && pr.ACR == p.ACR) || pr.hasAllAMR(p.AMR)
	if !confirmed {
		return challenge(fmt.Sprintf("уровень %q и методы %v не подтверждают второй фактор", pr.ACR, pr.AMR))
	}
	if p.MaxAge <= 0 {
		return nil
	}
	if pr.AuthTime.IsZero() {
		return challenge("в токене нет auth_time")
	}
	if age := now.Sub(pr.AuthTime); age > p.MaxAge {
		return challenge(fmt.Sprintf("аутентификация %s назад, допустимо %s", age.Round(time.Second), p.MaxAge))
	}
	return nil
}
