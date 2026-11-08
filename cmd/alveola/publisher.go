package main

import (
	"context"
	"errors"
	"io"

	identityassembly "alveola/internal/device/identity/adapter/assembly"
	"alveola/internal/platform/authz/permify/relpub"
	"alveola/internal/platform/config"
	tenantassembly "alveola/internal/tenant/adapter/assembly"
)

// publisherUsage — справка подкоманды outbox-publisher.
const publisherUsage = "использование: alveola outbox-publisher tenant|device"

// relationPublishers — tenant-outbox-publisher и device-outbox-publisher
// (go-module-structure.md, раздел 1): у каждого свой владелец данных.
// В кластере их запускают образы сервисов tenant и devices (R2.5.6); здесь —
// dev и тесты.
var relationPublishers = map[string]relpub.Spec{
	"tenant": tenantassembly.RelationPublisher,
	"device": identityassembly.RelationPublisher,
}

// outboxPublisherCmd — публикатор отношений движка авторизации (R1.3.2):
// alveola outbox-publisher tenant|device (relpub.Run).
func outboxPublisherCmd(ctx context.Context, args []string, _ io.Writer) error {
	if len(args) != 1 {
		return errors.New(publisherUsage)
	}
	spec, ok := relationPublishers[args[0]]
	if !ok {
		return errors.New(publisherUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return relpub.Run(ctx, cfg, spec, version)
}
