package main

import (
	"context"

	"alveola/internal/platform/config"
)

// serve загружает конфигурацию, собирает приложение и выполняет его до
// отмены ctx.
func serve(ctx context.Context) error {
	cfg, err := config.Load() // fail-fast при невалидной конфигурации
	if err != nil {
		return err
	}

	app, cleanup, err := InitializeApp(ctx, cfg)
	if err != nil {
		return err // cleanup не регистрируется: он не был получен
	}
	defer cleanup()

	return app.Run(ctx)
}
