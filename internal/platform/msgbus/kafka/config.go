package kafka

import (
	"alveola/internal/platform/config"
	"alveola/internal/platform/schemareg"
)

// FromConfig — подключение к Kafka по разделу kafka: общие у монолита и
// выделенных сервисов брокеры, TLS, пароли принципалов и реестр схем
// (R2.2.3; тело события — Avro с заголовком schema_id). producer —
// заголовок producer записей (06-data-contracts.md, раздел 3.0): имя и
// версия процесса.
func FromConfig(cfg config.Kafka, producer string) (Options, error) {
	opts := Options{Brokers: cfg.Brokers, Producer: producer, AutoCreateTopics: cfg.AutoCreateTopics}
	if cfg.CAFile != "" {
		var err error
		if opts.TLS, err = TLSConfig(cfg.CAFile); err != nil {
			return opts, err
		}
	}
	if cfg.CredentialsDir != "" {
		opts.Credentials = FileCredentials(cfg.CredentialsDir)
	}
	if cfg.SchemaRegistryURL != "" {
		reg, err := schemareg.New(cfg.SchemaRegistryURL, nil)
		if err != nil {
			return opts, err
		}
		opts.Registry = reg
	}
	return opts, nil
}
