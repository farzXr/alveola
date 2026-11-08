package main

import (
	"context"
	"io"

	admincli "alveola/internal/admin/adapter/cli"
)

// statusCmd — служебные операции дежурного над сводкой состояния платформы
// (admincli.Run). В кластере модуль работает сервисом admin (R2.5.6), и
// подкоманда — его: kubectl exec в под сервиса.
func statusCmd(ctx context.Context, args []string, stdout io.Writer) error {
	return admincli.Run(ctx, "alveola", args, stdout)
}
