// Package cli — служебная подкоманда tenant модуля Tenant Management
// (R0.3.1): создание организации без регистрации и просмотр её пределов.
// Её запускают монолит (alveola tenant) и сервис tenant (R2.5.6) — через
// тот же порт, что и приложение: в обход прикладного слоя запись не идёт.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	tenantdomain "alveola/internal/tenant/domain"
	tenantport "alveola/internal/tenant/port"
)

// usage — справка подкоманды; PROG заменяется именем программы.
const usage = `использование:
  PROG tenant create --name <имя> [--plan trial|basic|pro|enterprise]
  PROG tenant show --id <tenant_id>`

// Usage — справка подкоманды для программы prog.
func Usage(prog string) string { return strings.ReplaceAll(usage, "PROG", prog) }

// Run выполняет подкоманду tenant над портом модуля: в монолите — модуль в
// процессе, в сервисе tenant — он же под пользователем сервиса. prog — имя
// программы в справке.
func Run(ctx context.Context, svc tenantport.Tenant, prog string, args []string, stdout io.Writer) error {
	help := Usage(prog)
	if len(args) == 0 {
		return errors.New(help)
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("tenant create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		name := fs.String("name", "", "имя организации")
		plan := fs.String("plan", "trial", "тариф: trial, basic, pro, enterprise")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("tenant create: %w\n%s", err, help)
		}
		p, err := tenantdomain.ParsePlan(*plan)
		if err != nil {
			return err
		}
		resp, err := svc.CreateTenant(ctx, tenantport.CreateTenantRequest{Name: *name, Plan: p})
		if err != nil {
			return err
		}
		return printTenant(stdout, resp.Tenant)
	case "show":
		fs := flag.NewFlagSet("tenant show", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор организации")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("tenant show: %w\n%s", err, help)
		}
		tenantID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("tenant show: --id: %w", err)
		}
		t, err := svc.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: tenantID})
		if err != nil {
			return err
		}
		limits, err := svc.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: tenantID})
		if err != nil {
			return err
		}
		if err := printTenant(stdout, t.Tenant); err != nil {
			return err
		}
		return printLimits(stdout, limits)
	default:
		return fmt.Errorf("tenant: неизвестная операция %q\n%s", args[0], help)
	}
}

// printTenant печатает организацию строками «ключ: значение»: первая
// строка — tenant_id, её удобно взять в сценарии (| head -1 | cut -d' ' -f2).
func printTenant(w io.Writer, t tenantport.TenantInfo) error {
	lines := []string{
		"tenant_id: " + t.TenantID.String(),
		"name: " + t.Name,
		"plan: " + string(t.Plan),
		"status: " + string(t.Status),
		"created_at: " + t.CreatedAt.Format(time.RFC3339),
	}
	if !t.TrialEndsAt.IsZero() {
		lines = append(lines, "trial_ends_at: "+t.TrialEndsAt.Format(time.RFC3339))
	}
	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

func printLimits(w io.Writer, l tenantport.GetPlanLimitsResponse) error {
	channels := make([]string, len(l.AvailableChannels))
	for i, c := range l.AvailableChannels {
		channels[i] = string(c)
	}
	_, err := fmt.Fprintf(w, "device_limit: %d\nrules_per_device_limit: %d\nuser_limit: %d\n"+
		"site_limit: %d\nhistory_retention_days: %d\navailable_channels: %s\n"+
		"sms_quota_per_month: %d\nlimits_overridden: %t\n",
		l.DeviceLimit, l.RulesPerDeviceLimit, l.UserLimit, l.SiteLimit, l.HistoryRetentionDays,
		strings.Join(channels, ","), l.SMSQuotaPerMonth, l.LimitsOverridden)
	return err
}
