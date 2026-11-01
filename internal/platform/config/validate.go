package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-playground/validator/v10"
)

// validate — общий экземпляр: validator кэширует разбор структур и
// безопасен для конкурентного использования.
var validate = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	// В сообщениях — ключи конфигурации (http.addr), а не имена полей Go
	// (HTTP.Addr): именно ключ человек ищет в ConfigMap и в .env.
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if name == "-" {
			return ""
		}
		return name
	})
	// Встроенное правило hostname_port отвергает порт 0, а он нужен
	// тестам: слушатель на 127.0.0.1:0 получает свободный порт от ОС.
	if err := v.RegisterValidation("listen_addr", isListenAddr); err != nil {
		panic(err) // имя правила и функция заданы в коде: ошибка — дефект сборки
	}
	if err := v.RegisterValidation("aes256key", isAES256Key); err != nil {
		panic(err) // то же
	}
	if err := v.RegisterValidation("hmac256key", isHMAC256Key); err != nil {
		panic(err) // то же
	}
	if err := v.RegisterValidation("ch_identifier", isCHIdentifier); err != nil {
		panic(err) // то же
	}
	return v
}

// isListenAddr принимает адрес слушателя вида host:port либо :port.
func isListenAddr(fl validator.FieldLevel) bool {
	_, port, err := net.SplitHostPort(fl.Field().String())
	if err != nil {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n <= 65535
}

// isAES256Key принимает ключ AES-256 в base64: ровно 32 байта после
// декодирования. Проверка здесь, а не только в platform/crypto, — чтобы
// неверный ключ остановил процесс при загрузке конфигурации вместе с
// остальными ошибками.
func isAES256Key(fl validator.FieldLevel) bool {
	key, err := base64.StdEncoding.DecodeString(fl.Field().String())
	return err == nil && len(key) == 32
}

// isHMAC256Key принимает ключ HMAC-SHA256 в base64: не короче 32 байт
// после декодирования. Ключ короче размера выхода хеш-функции снижает
// стойкость имитовставки (RFC 2104, раздел 3); длиннее — допустим.
func isHMAC256Key(fl validator.FieldLevel) bool {
	key, err := base64.StdEncoding.DecodeString(fl.Field().String())
	return err == nil && len(key) >= 32
}

// chIdentifier — имя базы ClickHouse без кавычек: оно подставляется в
// CREATE DATABASE и в параметры подключения.
var chIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func isCHIdentifier(fl validator.FieldLevel) bool {
	return chIdentifier.MatchString(fl.Field().String())
}

// ErrInvalid — признак ошибки валидации: errors.Is(err, config.ErrInvalid).
var ErrInvalid = errors.New("конфигурация невалидна")

// ValidationError перечисляет все нарушения сразу: исправлять
// конфигурацию по одной ошибке за перезапуск — долго.
type ValidationError struct {
	// Problems — «ключ: правило», по одному на нарушение. Значения не
	// выводятся: среди них могут быть секреты.
	Problems []string
}

func (e *ValidationError) Error() string {
	return ErrInvalid.Error() + ": " + strings.Join(e.Problems, "; ")
}

// Is делает ошибку распознаваемой через errors.Is(err, ErrInvalid).
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

// Validate проверяет конфигурацию по правилам тегов validate и правилам,
// связывающим разделы (crossRules).
func (c Config) Validate() error {
	var problems []string
	if err := validate.Struct(c); err != nil {
		var fieldErrs validator.ValidationErrors
		if !errors.As(err, &fieldErrs) {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		for _, fe := range fieldErrs {
			problems = append(problems, configKey(fe.Namespace())+": "+describe(fe))
		}
	}
	problems = append(problems, c.crossRules()...)
	if len(problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: problems}
}

// crossRules — правила, которые тег validate одного поля не выражает:
// значение допустимо в зависимости от другого раздела.
func (c Config) crossRules() []string {
	var problems []string
	// Письмо несёт адрес получателя (персональные данные, 152-ФЗ;
	// 08-threat-model-and-data-protection.md, раздел 5.2) и показания: в
	// prod оно не идёт по сети открытым текстом. В staging none допустим —
	// там релей заменяет Mailpit.
	if c.App.Env == "prod" && c.SMTP.TLS == "none" {
		problems = append(problems, "smtp.tls: в prod допустимы starttls и tls")
	}
	// Кука сессии без Secure уходит по открытому соединению; вне dev — только
	// Secure. Имя с префиксом __Host- браузер без Secure не примет вовсе, и
	// вход «молча» не работал бы.
	if !c.Session.Secure {
		if c.App.Env != "dev" {
			problems = append(problems, "session.secure: false допустимо только в dev")
		}
		if strings.HasPrefix(c.Session.CookieName, "__Host-") {
			problems = append(problems, "session.cookie_name: имя с префиксом __Host- требует session.secure=true")
		}
	}
	// Ключи VAPID без контакта, контакт без ключей и половина пары — не
	// рабочий канал push, а отказ первой же доставки.
	w := c.WebPush
	set := 0
	for _, v := range []string{w.VAPIDPublicKey, w.VAPIDPrivateKey.Reveal(), w.Subject} {
		if v != "" {
			set++
		}
	}
	if set > 0 && set < 3 {
		problems = append(problems, "webpush: vapid_public_key, vapid_private_key и subject задаются вместе")
	}
	if w.Subject != "" && !strings.HasPrefix(w.Subject, "mailto:") && !strings.HasPrefix(w.Subject, "https://") {
		problems = append(problems, "webpush.subject: ожидается mailto: или https:")
	}
	// Половина учётных данных RuStore Push — не выключенный провайдер, а
	// отказ первой доставки (R2.7.3).
	if r := c.RuStorePush; (r.ProjectID == "") != (r.ServiceToken.Reveal() == "") {
		problems = append(problems, "rustore_push: project_id и service_token задаются вместе")
	}
	// Шина Kafka (R2.2.2): без адресов брокеров её нет; вне dev — только
	// TLS и SASL: события несут идентификаторы организаций и устройств, а
	// принципал без пароля обошёл бы права на топики (NFR-SEC-2).
	if c.Bus.Driver == "kafka" {
		if len(c.Kafka.Brokers) == 0 {
			problems = append(problems, "kafka.brokers: обязательно при bus.driver=kafka")
		}
		if c.App.Env != "dev" && (c.Kafka.CAFile == "" || c.Kafka.CredentialsDir == "") {
			problems = append(problems, "kafka.ca_file, kafka.credentials_dir: обязательны вне dev при bus.driver=kafka")
		}
		// Тело события вне dev — Avro по реестру (R2.2.3): без реестра
		// продюсер писал бы JSON без schema_id, мимо проверки схемы.
		if c.App.Env != "dev" && c.Kafka.SchemaRegistryURL == "" {
			problems = append(problems, "kafka.schema_registry_url: обязательно вне dev при bus.driver=kafka")
		}
	}
	if c.Kafka.AutoCreateTopics && c.App.Env != "dev" {
		problems = append(problems, "kafka.auto_create_topics: только dev — топики кластера задаёт kafka-topics.yaml")
	}
	// Движок авторизации без ключа вне dev — Permify без аутентификации:
	// любой под пространства имён мог бы и проверять, и писать отношения.
	if c.Authz.Engine == "permify" && c.App.Env != "dev" && c.Permify.Token.Reveal() == "" {
		problems = append(problems, "permify.token: обязательно вне dev при authz.engine=permify")
	}
	// Протокол PROXY без доверенных сетей отвергал бы каждое соединение
	// (заголовок обязателен только от них), а слушатель с адресом
	// служебного либо клиентского — конфликт портов при запуске.
	if p := c.Provisioning; p.Addr != "" {
		if p.ProxyProtocol && len(c.HTTP.TrustedProxies) == 0 {
			problems = append(problems, "provisioning.proxy_protocol: нужен http.trusted_proxies — сети балансировщика")
		}
		for _, other := range []string{c.HTTP.Addr, c.HTTP.SupportAddr, c.HTTP.OpsAddr} {
			if p.Addr == other {
				problems = append(problems, "provisioning.addr: совпадает с адресом другого слушателя http")
			}
		}
	}
	// Образы прошивки лежат в объектном хранилище: бакет без хранилища —
	// сервер OTA, отказывающий на первой проверке. Ключи доступа и образы
	// вне dev по открытому каналу не передаются.
	if c.Firmware.Bucket != "" && c.ObjectStore.Endpoint == "" {
		problems = append(problems, "firmware.bucket: нужен objectstore.endpoint")
	}
	// Архивы выгрузки данных организации — там же (R1.5.2).
	if c.DataLifecycle.Bucket != "" && c.ObjectStore.Endpoint == "" {
		problems = append(problems, "datalifecycle.bucket: нужен objectstore.endpoint")
	}
	if c.ObjectStore.Endpoint != "" && !c.ObjectStore.TLS && c.App.Env != "dev" {
		problems = append(problems, "objectstore.tls: false допустимо только в dev")
	}
	// Ключи организаций в OpenBao (R2.1.4): без адреса и без способа входа
	// процесс не прочитал бы ни одного ключа, а готовый токен вне dev —
	// долгоживущий секрет в окружении вместо короткого токена роли.
	if c.Crypto.KeyStore == "openbao" {
		if c.OpenBao.Addr == "" {
			problems = append(problems, "openbao.addr: обязательно при crypto.keystore=openbao")
		}
		if c.OpenBao.Role == "" && c.OpenBao.Token.Reveal() == "" {
			problems = append(problems, "openbao.role: обязательно при crypto.keystore=openbao (либо openbao.token в dev)")
		}
		if c.OpenBao.Token.Reveal() != "" && c.App.Env != "dev" {
			problems = append(problems, "openbao.token: допустимо только в dev — в кластере вход по учётной записи (openbao.role)")
		}
	}
	// Очередь уведомлений (R2.4.1): содержимое сообщений — снимок тревоги
	// организации; вне dev — только TLS. Без пользователя брокер отверг бы
	// первое же подключение, а объявление топологии требует прав configure,
	// которых у пользователя приложения в кластере нет.
	if r := c.RabbitMQ; r.URL != "" {
		scheme, _, _ := strings.Cut(r.URL, "://")
		switch {
		case scheme != "amqp" && scheme != "amqps":
			problems = append(problems, "rabbitmq.url: ожидается amqp:// или amqps://")
		case scheme == "amqp" && c.App.Env != "dev":
			problems = append(problems, "rabbitmq.url: amqp:// без TLS допустим только в dev")
		}
		if r.Username == "" {
			problems = append(problems, "rabbitmq.username: обязательно при rabbitmq.url")
		}
		if r.DeclareTopology && c.App.Env == "prod" {
			problems = append(problems, "rabbitmq.declare_topology: в prod топологию объявляет оператор")
		}
	}
	return problems
}

// configKey убирает имя корневого типа: Config.http.addr → http.addr.
func configKey(namespace string) string {
	_, key, found := strings.Cut(namespace, ".")
	if !found {
		return namespace
	}
	return key
}

// describe — правило, которое нарушено, без значения поля.
func describe(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "обязательное значение"
	case "oneof":
		return "допустимые значения: " + fe.Param()
	case "listen_addr":
		return "ожидается адрес вида host:port или :port"
	case "url":
		return "ожидается абсолютный URL"
	case "http_url":
		return "ожидается адрес http:// или https://"
	case "nefield":
		return "не должно совпадать с " + fe.Param()
	case "gt":
		return "должно быть больше " + fe.Param()
	case "min":
		return "длина не меньше " + fe.Param()
	case "hostname_port":
		return "ожидается адрес вида host:port"
	case "ch_identifier":
		return "ожидается имя из латинских букв, цифр и подчёркивания"
	case "gte":
		return "должно быть не меньше " + fe.Param()
	case "lte":
		return "должно быть не больше " + fe.Param()
	case "cidr":
		return "ожидается сеть в записи CIDR (10.0.0.0/8)"
	case "dir":
		return "ожидается существующий каталог"
	case "required_with":
		return "обязательное значение, если задано " + fe.Param()
	case "email":
		return "ожидается адрес электронной почты"
	case "aes256key":
		return "ожидается ключ AES-256: 32 байта в base64 (openssl rand -base64 32)"
	case "hmac256key":
		return "ожидается ключ HMAC-SHA256: не меньше 32 байт в base64 (openssl rand -base64 32)"
	default:
		if fe.Param() != "" {
			return "нарушено правило " + fe.Tag() + "=" + fe.Param()
		}
		return "нарушено правило " + fe.Tag()
	}
}
