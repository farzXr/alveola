package kafka

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// TLSConfig — TLS к брокерам с доверием к CA кластера из файла caFile
// (Secret alveola-cluster-ca-cert, скопированный install.sh в
// пространство имён приложения). Файл может содержать несколько
// сертификатов: при обновлении CA Strimzi какое-то время держит старый и
// новый. Файл перечитывается при изменении времени модификации: обновлённый
// CA доходит до новых соединений без перезапуска процесса.
//
// Цепочку и имя брокера проверяет VerifyConnection по текущему набору CA;
// стандартная проверка отключена только потому, что набор корней в
// tls.Config неизменяем.
func TLSConfig(caFile string) (*tls.Config, error) {
	r := &caReloader{file: caFile}
	if _, err := r.pool(); err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// #nosec G402 -- цепочка и имя проверяются в VerifyConnection по перечитываемому набору CA
		InsecureSkipVerify: true,
		VerifyConnection:   r.verify,
	}, nil
}

// caReloader — набор CA из файла, перечитываемый при его изменении.
type caReloader struct {
	file string

	mu    sync.Mutex
	mod   time.Time
	size  int64
	roots *x509.CertPool
}

func (r *caReloader) pool() (*x509.CertPool, error) {
	st, err := os.Stat(r.file)
	if err != nil {
		return nil, fmt.Errorf("msgbus/kafka: CA кластера: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.roots != nil && st.ModTime().Equal(r.mod) && st.Size() == r.size {
		return r.roots, nil
	}
	pem, err := os.ReadFile(r.file)
	if err != nil {
		return nil, fmt.Errorf("msgbus/kafka: CA кластера: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("msgbus/kafka: в %s нет сертификатов PEM", r.file)
	}
	r.roots, r.mod, r.size = roots, st.ModTime(), st.Size()
	return roots, nil
}

// verify — проверка сертификата брокера: цепочка до CA кластера и имя
// (SNI, которое клиент задаёт по адресу брокера).
//
// Пустое имя — отказ: при адресе брокера в виде IP клиент TLS не передаёт
// SNI и cs.ServerName пуст, а x509 с пустым DNSName имя не проверяет —
// подошёл бы сертификат любого брокера, выпущенный тем же CA. Сертификаты
// брокеров Strimzi содержат только DNS-имена, брокеры объявляют себя
// DNS-именами, поэтому подключение по IP и так не может пройти проверку.
func (r *caReloader) verify(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("msgbus/kafka: брокер не предъявил сертификат")
	}
	if cs.ServerName == "" {
		return errors.New("msgbus/kafka: имя брокера неизвестно (адрес — IP?): сертификат не с чем сверить")
	}
	roots, err := r.pool()
	if err != nil {
		return err
	}
	inter := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	_, err = cs.PeerCertificates[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: inter,
		DNSName:       cs.ServerName,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return err
}

// FileCredentials — пароли принципалов из каталога dir: файл с именем
// принципала (ключ password Secret принципала, скопированный install.sh).
// Файл читается при каждой аутентификации соединения: новый пароль,
// смонтированный kubelet, действует без перезапуска процесса.
func FileCredentials(dir string) Credentials {
	return func(_ context.Context, principal string) (string, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return "", fmt.Errorf("msgbus/kafka: каталог паролей: %w", err)
		}
		defer root.Close() //nolint:errcheck // каталог открыт только на чтение
		b, err := root.ReadFile(principal)
		if err != nil {
			return "", fmt.Errorf("msgbus/kafka: пароль принципала %s: %w", principal, err)
		}
		pass := strings.TrimSpace(string(b))
		if pass == "" {
			return "", fmt.Errorf("msgbus/kafka: пустой пароль принципала %s", principal)
		}
		return pass, nil
	}
}
