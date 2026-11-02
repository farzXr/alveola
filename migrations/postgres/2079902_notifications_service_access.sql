-- +goose Up
-- R2.5.2 — выделение Notifications: сервис читает шину сам, а монолит
-- теряет права на схему notifications там, где сервис развёрнут.
--
-- Права монолита на схему переходят с общей рабочей роли alveola_app на
-- группу alveola_svc_notifications, а пользователь alveola входит в неё с
-- наследованием. Отзыв и возврат теперь одно членство, а не перебор таблиц:
-- его ведёт `alveola migrate service-access` по значению
-- services.notifications (00-conventions.md, раздел 10.1). Роль alveola_app
-- остаётся в политиках схемы: это не права, а адресат политики, и сверка
-- изоляции требует её на каждой таблице организации.
--
-- Новая таблица схемы notifications выдаётся группе, а не alveola_app.
--
-- alveola_data_eraser теряет схему: удаление данных организации в ней с
-- R2.5.1 идёт ролью alveola_notifications_eraser (И-16), а общая роль
-- осталась бы у монолита и после отзыва.
--
-- platform.bus_deliveries — журнал доставок шины, нужен потребителю Kafka
-- для идемпотентности. Таблица общая, поэтому сервису видны только строки
-- его потребителей (префикс notification. — тот же, что у групп в
-- deploy/staging/kafka-users.yaml): чужие ключи партиционирования содержат
-- идентификаторы устройств. Монолиту политика ничего не меняет.
--
-- alveola_dlq_writer (И-7) — запись отказа в platform.failed_messages рядом
-- с топиком *.dlq.v1: шина не отпускает раздел без этой записи.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

GRANT alveola_svc_notifications TO alveola WITH INHERIT TRUE, SET FALSE;
GRANT alveola_dlq_writer TO alveola_notifications WITH INHERIT FALSE, SET TRUE;

-- Функции очереди river: EXECUTE выдан рабочей роли поимённо (river.go), а
-- очередь теперь выполняет сервис.
-- +goose StatementBegin
DO $$
DECLARE
    f text;
BEGIN
    FOR f IN
        SELECT p.oid::regprocedure::text
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'notifications'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_notifications', f);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', f);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA notifications FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA notifications FROM alveola_app;
REVOKE USAGE ON SCHEMA notifications FROM alveola_app;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['notification_deliveries', 'contact_channels', 'alert_progress', 'notification_preferences', 'push_policies'] LOOP
        EXECUTE format('DROP POLICY eraser_read ON notifications.%I', t);
        EXECUTE format('DROP POLICY eraser_delete ON notifications.%I', t);
        EXECUTE format('REVOKE ALL ON notifications.%I FROM alveola_data_eraser', t);
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA notifications FROM alveola_data_eraser;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_notifications;
ALTER TABLE platform.bus_deliveries ENABLE ROW LEVEL SECURITY;
CREATE POLICY bus_deliveries_app ON platform.bus_deliveries TO alveola_app
    USING (true) WITH CHECK (true);
CREATE POLICY bus_deliveries_notifications ON platform.bus_deliveries TO alveola_svc_notifications
    USING (consumer LIKE 'notification.%') WITH CHECK (consumer LIKE 'notification.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_notifications ON platform.bus_deliveries;
DROP POLICY bus_deliveries_app ON platform.bus_deliveries;
ALTER TABLE platform.bus_deliveries DISABLE ROW LEVEL SECURITY;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_notifications;

GRANT USAGE ON SCHEMA notifications TO alveola_data_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
    r record;
BEGIN
    FOREACH t IN ARRAY ARRAY['notification_deliveries', 'contact_channels', 'alert_progress', 'notification_preferences', 'push_policies'] LOOP
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON notifications.%I TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON notifications.%I FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON notifications.%I FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
    GRANT USAGE ON SCHEMA notifications TO alveola_app;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'notifications'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_notifications'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_notifications', r.func);
    END LOOP;
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_notifications' AND table_schema = 'notifications'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON notifications.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'notifications' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_notifications'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE notifications.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE alveola_dlq_writer FROM alveola_notifications;
REVOKE alveola_svc_notifications FROM alveola;
