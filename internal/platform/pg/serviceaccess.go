package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// NotificationsGroup — группа прав на схему notifications: в неё входят
// пользователь сервиса и, пока модуль работает в процессе, alveola.
const NotificationsGroup = "alveola_svc_notifications"

// ServiceAccessRoles — роли alveola, членством в которых управляет не
// миграция и не манифест кластера, а ApplyServiceAccess: их нет в inRoles,
// иначе оператор CloudNativePG вернул бы отозванное.
var ServiceAccessRoles = []string{NotificationsGroup, RoleNotificationsEraser.String()}

// ApplyServiceAccess приводит права пользователя alveola на схему
// notifications к месту работы модуля (R2.5.2): detached — модуль выделен в
// сервис, членство отзывается; иначе — выдаётся, так откат к модулю в
// процессе возвращает права тем же шагом. Выполняет владелец схем: роли
// созданы им, и членство выдано от его имени. Повтор безопасен.
func ApplyServiceAccess(ctx context.Context, conn *pgx.Conn, detached bool) error {
	stmts := []string{
		"GRANT " + NotificationsGroup + " TO alveola WITH INHERIT TRUE, SET FALSE",
		"GRANT " + RoleNotificationsEraser.String() + " TO alveola WITH INHERIT FALSE, SET TRUE",
	}
	if detached {
		stmts = []string{
			"REVOKE " + NotificationsGroup + " FROM alveola",
			"REVOKE " + RoleNotificationsEraser.String() + " FROM alveola",
		}
	}
	for _, stmt := range stmts {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("pg: права на схему notifications: %w", err)
		}
	}
	return nil
}
