package testkit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kmsg"
)

// KafkaUser — принципал шины из манифеста KafkaUser оператора Strimzi
// (deploy/staging/kafka-users.yaml, R2.2.1): имя — принципал User:<имя>,
// права — spec.authorization.acls.
type KafkaUser struct {
	Name string
	ACLs []KafkaACL
}

// KafkaACL — элемент spec.authorization.acls KafkaUser (тип simple).
type KafkaACL struct {
	Resource struct {
		// Type — topic, group, cluster, transactionalId.
		Type string `json:"type"`
		Name string `json:"name"`
		// PatternType — literal (по умолчанию) или prefix.
		PatternType string `json:"patternType"`
	} `json:"resource"`
	Operations []string `json:"operations"`
	// Host — "*" по умолчанию.
	Host string `json:"host"`
	// Type — allow (по умолчанию) или deny.
	Type string `json:"type"`
}

// KafkaTopic — топик из манифеста KafkaTopic оператора Strimzi
// (deploy/staging/kafka-topics.yaml, R2.2.1).
type KafkaTopic struct {
	Name       string
	Partitions int32
	Replicas   int16
	Config     map[string]any
}

// KafkaUsers читает манифесты KafkaUser из многодокументного файла path
// (путь от корня репозитория). Документы других видов пропускаются.
func KafkaUsers(t testing.TB, path string) []KafkaUser {
	t.Helper()
	var users []KafkaUser
	for _, buf := range kafkaManifests(t, path, "KafkaUser") {
		var u struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Authorization struct {
					Type string     `json:"type"`
					ACLs []KafkaACL `json:"acls"`
				} `json:"authorization"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(buf, &u); err != nil {
			t.Fatalf("testkit: KafkaUser в %s: %v", path, err)
		}
		if u.Spec.Authorization.Type != "simple" {
			t.Fatalf("testkit: KafkaUser %s: authorization.type %q, ожидался simple", u.Metadata.Name, u.Spec.Authorization.Type)
		}
		users = append(users, KafkaUser{Name: u.Metadata.Name, ACLs: u.Spec.Authorization.ACLs})
	}
	return users
}

// KafkaTopics читает манифесты KafkaTopic из многодокументного файла path
// (путь от корня репозитория).
func KafkaTopics(t testing.TB, path string) []KafkaTopic {
	t.Helper()
	var topics []KafkaTopic
	for _, buf := range kafkaManifests(t, path, "KafkaTopic") {
		var m struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				// TopicName — имя топика, если оно не совпадает с именем ресурса.
				TopicName  string         `json:"topicName"`
				Partitions int32          `json:"partitions"`
				Replicas   int16          `json:"replicas"`
				Config     map[string]any `json:"config"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(buf, &m); err != nil {
			t.Fatalf("testkit: KafkaTopic в %s: %v", path, err)
		}
		name := m.Spec.TopicName
		if name == "" {
			name = m.Metadata.Name
		}
		topics = append(topics, KafkaTopic{Name: name, Partitions: m.Spec.Partitions, Replicas: m.Spec.Replicas, Config: m.Spec.Config})
	}
	return topics
}

// kafkaManifests возвращает документы вида kind из многодокументного файла
// path в JSON: парсер YAML отдаёт map[string]any, а у ресурсов
// фиксированная структура. Файл без таких документов — ошибка теста.
func kafkaManifests(t testing.TB, path, kind string) [][]byte {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	raw, err := os.ReadFile(root + "/" + path) // #nosec G304 -- путь задаёт тест
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	var docs [][]byte
	for doc := range strings.SplitSeq(string(raw), "\n---\n") {
		m, err := yaml.Parser().Unmarshal([]byte(doc))
		if err != nil {
			t.Fatalf("testkit: разбор %s: %v", path, err)
		}
		if m["kind"] != kind {
			continue
		}
		buf, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("testkit: %v", err)
		}
		docs = append(docs, buf)
	}
	if len(docs) == 0 {
		t.Fatalf("testkit: в %s нет %s", path, kind)
	}
	return docs
}

// ApplyUsers заводит на брокере принципалов users так, как это делает
// оператор пользователей Strimzi: учётную запись SCRAM-SHA-512 со
// случайным паролем и ACL из манифеста. Возвращает пароли по именам.
func (b KafkaBroker) ApplyUsers(t testing.TB, users []KafkaUser) map[string]string {
	t.Helper()
	adm := b.Admin(t)
	passwords := map[string]string{}
	var upserts []kadm.UpsertSCRAM
	for _, u := range users {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			t.Fatalf("testkit: %v", err)
		}
		passwords[u.Name] = hex.EncodeToString(buf)
		upserts = append(upserts, kadm.UpsertSCRAM{User: u.Name, Mechanism: kadm.ScramSha512, Iterations: 4096, Password: passwords[u.Name]})
	}
	res, err := adm.AlterUserSCRAMs(t.Context(), nil, upserts)
	if err != nil {
		t.Fatalf("testkit: учётные записи SCRAM: %v", err)
	}
	if err := res.Error(); err != nil {
		t.Fatalf("testkit: учётные записи SCRAM: %v", err)
	}
	for _, u := range users {
		for _, a := range u.ACLs {
			acl, err := aclBuilder(u.Name, a)
			if err != nil {
				t.Fatalf("testkit: KafkaUser %s: %v", u.Name, err)
			}
			created, err := adm.CreateACLs(t.Context(), acl)
			if err != nil {
				t.Fatalf("testkit: ACL %s: %v", u.Name, err)
			}
			for _, c := range created {
				if c.Err != nil {
					t.Fatalf("testkit: ACL %s %s %s: %v", u.Name, c.Type, c.Name, c.Err)
				}
			}
		}
	}
	return passwords
}

// aclBuilder переводит элемент ACL манифеста в запрос CreateACLs: те же
// принципал, хост, ресурс, шаблон имени и операции, что передал бы брокеру
// оператор пользователей.
func aclBuilder(user string, a KafkaACL) (*kadm.ACLBuilder, error) {
	b := kadm.NewACLs()
	principal := "User:" + user
	host := a.Host
	if host == "" {
		host = "*"
	}
	switch strings.ToLower(a.Type) {
	case "", "allow":
		b.Allow(principal).AllowHosts(host)
	case "deny":
		b.Deny(principal).DenyHosts(host)
	default:
		return nil, fmt.Errorf("неизвестный type %q", a.Type)
	}
	switch a.Resource.Type {
	case "topic":
		b.Topics(a.Resource.Name)
	case "group":
		b.Groups(a.Resource.Name)
	case "cluster":
		b.Clusters()
	case "transactionalId":
		b.TransactionalIDs(a.Resource.Name)
	default:
		return nil, fmt.Errorf("неизвестный тип ресурса %q", a.Resource.Type)
	}
	pattern := kadm.ACLPatternLiteral
	switch a.Resource.PatternType {
	case "", "literal":
	case "prefix":
		pattern = kadm.ACLPatternPrefixed
	default:
		return nil, fmt.Errorf("неизвестный patternType %q", a.Resource.PatternType)
	}
	b.ResourcePatternType(pattern)
	ops := make([]kadm.ACLOperation, 0, len(a.Operations))
	for _, o := range a.Operations {
		op, err := kmsg.ParseACLOperation(o)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	b.Operations(ops...)
	return b, nil
}
