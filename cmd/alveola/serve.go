package main

import (
	"context"
	"errors"

	"alveola/internal/platform/config"
)

// errCoreDetached — модули tenant, identity, admin и планировщик в
// монолите работают только в процессе (R2.5.6): переключателя на клиента
// сервиса у них нет. С этими значениями монолит работал бы без прав на
// их схемы (migrate service-access их отзывает), поэтому не запускается.
var errCoreDetached = errors.New("services.tenant, services.identity, services.admin и services.scheduler " +
	"— для выделенных сервисов и migrate service-access; процесс serve с ними не запускается")

// coreDetached — задано значение выделенного сервиса ядра.
func coreDetached(s config.Services) bool {
	return s.Tenant != "" || s.Identity != "" || s.Admin != "" || s.Scheduler
}

// serve загружает конфигурацию, собирает приложение и выполняет его до
// отмены ctx.
func serve(ctx context.Context) error {
	cfg, err := config.Load() // fail-fast при невалидной конфигурации
	if err != nil {
		return err
	}
	if coreDetached(cfg.Services) {
		return errCoreDetached
	}

	app, cleanup, err := InitializeApp(ctx, cfg)
	if err != nil {
		return err // cleanup не регистрируется: он не был получен
	}
	defer cleanup()

	return app.Run(ctx)
}
