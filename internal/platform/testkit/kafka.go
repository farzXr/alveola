package testkit

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

// KafkaImage — брокер Kafka тестов (R2.2.1): официальный образ проекта
// Apache Kafka той же версии, что в кластере (Strimzi 1.3.0, Kafka 4.3.1;
// 00-conventions.md, раздел 3.3); лицензия Apache 2.0, как у всей Kafka.
// Образы bitnami/kafka и confluentinc/cp-kafka не берутся: первый снят с
// бесплатной раздачи, второй — сборка поставщика со своими условиями.
//
// Вариант на JVM, а не apache/kafka-native (GraalVM, запуск за секунду):
// в native-сборке не работает SASL — брокер рвёт соединение на
// SASLAuthenticate («Unable to find suitable Subject#doAs or
// Subject#callAs implementation»), а шаг 6 набора изоляции проверяет
// именно SCRAM-SHA-512 и ACL. Брокер один на пакет тестов, поэтому
// запуск JVM (5–10 с) оплачивается один раз; куча ограничена 512 МБ.
const KafkaImage = "apache/kafka:4.3.1"

// Порты слушателей внутри контейнера.
const (
	kafkaPlainPort      = "9092/tcp" // PLAINTEXT, суперпользователь ANONYMOUS
	kafkaSASLPort       = "9094/tcp" // SASL_PLAINTEXT, SCRAM-SHA-512, проверка ACL
	kafkaControllerPort = "9093"     // контроллер KRaft, только внутри контейнера
	kafkaContainerPort  = "9095/tcp" // PLAINTEXT для других контейнеров (Kafka Connect, R2.2.5)
)

// KafkaBroker — брокер Kafka, общий для всех тестов пакета. Логического
// разделения у брокера нет: тесты разделяются уникальными именами топиков
// и групп потребителей (KafkaBroker.Topic).
//
// У брокера два внешних слушателя (R2.2.1):
//   - Brokers — без аутентификации; клиент на нём — суперпользователь
//     (User:ANONYMOUS в super.users): адаптер шины в тестах, создание
//     топиков, учётных записей SCRAM и ACL;
//   - SASLBrokers — SCRAM-SHA-512 с проверкой прав StandardAuthorizer и
//     allow.everyone.if.no.acl.found=false, как слушатель кластера
//     Strimzi: на нём принципал видит только то, что разрешают его ACL
//     (шаг 6 набора изоляции).
type KafkaBroker struct {
	// Brokers — адреса слушателя без аутентификации, host:port.
	Brokers []string
	// SASLBrokers — адреса слушателя SCRAM-SHA-512, host:port.
	SASLBrokers []string
	// ContainerBrokers — адреса слушателя без аутентификации для контейнеров:
	// брокер объявляет клиентам адрес, а localhost машины теста из другого
	// контейнера недоступен (host.docker.internal:port).
	ContainerBrokers []string
}

// Admin возвращает административный клиент суперпользователя (слушатель
// Brokers). Клиент закрывается по завершении теста.
func (b KafkaBroker) Admin(t testing.TB) *kadm.Client {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Brokers...))
	if err != nil {
		t.Fatalf("testkit: клиент Kafka: %v", err)
	}
	t.Cleanup(cl.Close)
	return kadm.NewClient(cl)
}

// Client возвращает клиент принципала user с паролем password
// (SCRAM-SHA-512, слушатель SASLBrokers) с дополнительными параметрами
// opts. Клиент закрывается по завершении теста.
func (b KafkaBroker) Client(t testing.TB, user, password string, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	all := append([]kgo.Opt{
		kgo.SeedBrokers(b.SASLBrokers...),
		kgo.SASL(scram.Auth{User: user, Pass: password}.AsSha512Mechanism()),
	}, opts...)
	cl, err := kgo.NewClient(all...)
	if err != nil {
		t.Fatalf("testkit: клиент Kafka %s: %v", user, err)
	}
	t.Cleanup(cl.Close)
	return cl
}

// Topic возвращает уникальное имя топика теста с основой base: тесты
// пакета делят один брокер.
func (b KafkaBroker) Topic(t testing.TB, base string) string {
	t.Helper()
	name := strings.NewReplacer("/", ".", " ", "-").Replace(strings.ToLower(t.Name()))
	if len(name) > 120 {
		name = name[:120]
	}
	return fmt.Sprintf("%s.%s.%d", base, name, time.Now().UnixNano())
}

// CreateTopics создаёт топики с partitions разделами (фактор репликации 1:
// узел один). Уже существующий топик — не ошибка.
func (b KafkaBroker) CreateTopics(t testing.TB, partitions int32, topics ...string) {
	t.Helper()
	resp, err := b.Admin(t).CreateTopics(t.Context(), partitions, 1, nil, topics...)
	if err != nil {
		t.Fatalf("testkit: создание топиков %v: %v", topics, err)
	}
	for _, r := range resp {
		if r.Err != nil && !strings.Contains(r.Err.Error(), "TOPIC_ALREADY_EXISTS") {
			t.Fatalf("testkit: создание топика %s: %v", r.Topic, r.Err)
		}
	}
}

// CreateCompactedTopics создаёт топики с уплотнением журнала: топики
// конфигурации Kafka Connect. Автосоздания у брокера нет.
func (b KafkaBroker) CreateCompactedTopics(t testing.TB, topics ...string) {
	t.Helper()
	compact := "compact"
	resp, err := b.Admin(t).CreateTopics(t.Context(), 1, 1, map[string]*string{"cleanup.policy": &compact}, topics...)
	if err != nil {
		t.Fatalf("testkit: создание топиков %v: %v", topics, err)
	}
	for _, r := range resp {
		if r.Err != nil && !strings.Contains(r.Err.Error(), "TOPIC_ALREADY_EXISTS") {
			t.Fatalf("testkit: создание топика %s: %v", r.Topic, r.Err)
		}
	}
}

var kafkaStart = sync.OnceValues(startKafka)

// Kafka возвращает брокер Kafka пакета, запуская его при первом вызове.
func Kafka(t testing.TB) KafkaBroker {
	t.Helper()
	b, err := kafkaStart()
	if err != nil {
		t.Fatalf("testkit: запуск Kafka: %v", err)
	}
	return b
}

// kafkaStarter — команда контейнера: дождаться файла с адресами для
// объявления клиентам и только тогда запустить брокер. Адреса
// (advertised.listeners) содержат порты, которые Docker назначает при
// запуске контейнера, и до запуска неизвестны; файл копирует хук PostStarts.
const kafkaStarter = `while [ ! -f /tmp/advertised ]; do sleep 0.1; done
export KAFKA_ADVERTISED_LISTENERS="$(cat /tmp/advertised)"
exec /etc/kafka/docker/run`

func startKafka() (KafkaBroker, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := testcontainers.Run(ctx, KafkaImage,
		testcontainers.WithExposedPorts(kafkaPlainPort, kafkaSASLPort, kafkaContainerPort),
		testcontainers.WithEntrypoint("sh", "-c"),
		testcontainers.WithCmd(kafkaStarter),
		testcontainers.WithEnv(map[string]string{
			// Один узел KRaft: брокер и контроллер в одном процессе.
			"CLUSTER_ID":                           "YWx2ZW9sYS10ZXN0a2l0LQ",
			"KAFKA_NODE_ID":                        "1",
			"KAFKA_PROCESS_ROLES":                  "broker,controller",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":       "1@localhost:" + kafkaControllerPort,
			"KAFKA_CONTROLLER_LISTENER_NAMES":      "CONTROLLER",
			"KAFKA_INTER_BROKER_LISTENER_NAME":     "PLAINTEXT",
			"KAFKA_LISTENERS":                      "PLAINTEXT://:9092,CONTROLLER://:" + kafkaControllerPort + ",SASL://:9094,CONTAINER://:9095",
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP": "PLAINTEXT:PLAINTEXT,CONTROLLER:PLAINTEXT,SASL:SASL_PLAINTEXT,CONTAINER:PLAINTEXT",
			"KAFKA_SASL_ENABLED_MECHANISMS":        "SCRAM-SHA-512",
			// listener.name.sasl.scram-sha-512.sasl.jaas.config: в образе
			// «___» переменной — дефис имени параметра, «_» — точка.
			"KAFKA_LISTENER_NAME_SASL_SCRAM___SHA___512_SASL_JAAS_CONFIG": "org.apache.kafka.common.security.scram.ScramLoginModule required;",
			// Права — как у кластера Strimzi (authorization: simple): без ACL
			// нет доступа. Слушатели PLAINTEXT и CONTROLLER дают принципал
			// ANONYMOUS — суперпользователь для подготовки теста.
			"KAFKA_AUTHORIZER_CLASS_NAME":                            "org.apache.kafka.metadata.authorizer.StandardAuthorizer",
			"KAFKA_SUPER_USERS":                                      "User:ANONYMOUS",
			"KAFKA_ALLOW_EVERYONE_IF_NO_ACL_FOUND":                   "false",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":                        "false",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":                 "1",
			"KAFKA_OFFSETS_TOPIC_NUM_PARTITIONS":                     "3",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":                    "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":                 "0",
			"KAFKA_SHARE_COORDINATOR_STATE_TOPIC_REPLICATION_FACTOR": "1",
			"KAFKA_SHARE_COORDINATOR_STATE_TOPIC_MIN_ISR":            "1",
		}),
		testcontainers.WithAdditionalLifecycleHooks(testcontainers.ContainerLifecycleHooks{
			PostStarts: []testcontainers.ContainerHook{advertiseKafka},
		}),
		testcontainers.WithWaitStrategy(wait.ForLog("Kafka Server started").WithStartupTimeout(2*time.Minute)),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return KafkaBroker{}, fmt.Errorf("контейнер %s: %w", KafkaImage, err)
	}
	plain, err := mappedAddr(ctx, c, kafkaPlainPort)
	if err != nil {
		return KafkaBroker{}, err
	}
	sasl, err := mappedAddr(ctx, c, kafkaSASLPort)
	if err != nil {
		return KafkaBroker{}, err
	}
	other, err := containerAddr(ctx, c)
	if err != nil {
		return KafkaBroker{}, err
	}
	return KafkaBroker{Brokers: []string{plain}, SASLBrokers: []string{sasl}, ContainerBrokers: []string{other}}, nil
}

// containerAddr — адрес слушателя для других контейнеров: порт, опубликованный
// на машине, по имени машины из контейнера.
func containerAddr(ctx context.Context, c testcontainers.Container) (string, error) {
	p, err := c.MappedPort(ctx, kafkaContainerPort)
	if err != nil {
		return "", err
	}
	return "host.docker.internal:" + p.Port(), nil
}

// advertiseKafka записывает в контейнер адреса слушателей, по которым
// клиенты на машине теста достанут брокер, — после запуска, когда порты
// назначены.
func advertiseKafka(ctx context.Context, c testcontainers.Container) error {
	plain, err := mappedAddr(ctx, c, kafkaPlainPort)
	if err != nil {
		return err
	}
	sasl, err := mappedAddr(ctx, c, kafkaSASLPort)
	if err != nil {
		return err
	}
	other, err := containerAddr(ctx, c)
	if err != nil {
		return err
	}
	advertised := "PLAINTEXT://" + plain + ",SASL://" + sasl + ",CONTAINER://" + other
	return c.CopyToContainer(ctx, []byte(advertised), "/tmp/advertised", 0o644)
}

func mappedAddr(ctx context.Context, c testcontainers.Container, port string) (string, error) {
	host, err := c.Host(ctx)
	if err != nil {
		return "", err
	}
	p, err := c.MappedPort(ctx, port)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(host, p.Port()), nil
}
