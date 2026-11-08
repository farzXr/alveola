// Package cli — служебная подкоманда status модуля Platform Admin & Audit
// (R1.7.2): сводка состояния платформы, инциденты без оповещения и окна
// планового обслуживания. Её запускают монолит (alveola status) и сервис
// admin (R2.5.6) — пользователем своего процесса.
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

	adminrepo "alveola/internal/admin/adapter/repo"
	adminhealth "alveola/internal/admin/app/health"
	admindomain "alveola/internal/admin/domain"
	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
)

// usage — справка подкоманды; PROG заменяется именем программы.
const usage = `использование:
  PROG status show
  PROG status incident open --severity sev1|sev2|sev3 --impact outage|degraded --summary <текст> [--started <RFC 3339>]
  PROG status incident resolve --id <incident_id> [--at <RFC 3339>]
  PROG status maintenance announce --from <RFC 3339> --to <RFC 3339> --description <текст> [--no-critical-delivery]
  PROG status maintenance cancel --id <window_id>`

// Usage — справка подкоманды для программы prog.
func Usage(prog string) string { return strings.ReplaceAll(usage, "PROG", prog) }

// command — подкоманда со справкой своей программы.
type command struct{ help string }

// Run — служебные операции дежурного над сводкой состояния
// платформы (FR-36, US-803; R1.7.2): инцидент без оповещения (подозрение
// на нарушение изоляции, отказ внешнего провайдера — 13-runbook.md, 4.4,
// 4.5, 4.27: «уведомить клиентов через страницу состояния») и окно
// планового обслуживания (13-runbook.md, раздел 5). RPC для них в
// admin.proto нет — операции вызывают прикладной сервис модуля напрямую
// (00-conventions.md, раздел 2.2). Текст инцидента и описание окна видят
// все клиенты: без технических подробностей и персональных данных. В
// кластере — kubectl exec в под приложения.
func Run(ctx context.Context, prog string, args []string, stdout io.Writer) error {
	c := command{help: Usage(prog)}
	if len(args) == 0 {
		return errors.New(c.help)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	svc := adminhealth.New(adminrepo.NewHealth(pool), clock.System{}, cfg.Status.DashboardURL)
	op := args[0]
	if len(args) > 1 && (op == "incident" || op == "maintenance") {
		op += " " + args[1]
		args = args[1:]
	}
	switch op {
	case "show":
		return c.statusShow(ctx, svc, stdout)
	case "incident open":
		return c.statusIncidentOpen(ctx, svc, args[1:], stdout)
	case "incident resolve":
		return c.statusIncidentResolve(ctx, svc, args[1:], stdout)
	case "maintenance announce":
		return c.statusMaintenanceAnnounce(ctx, svc, args[1:], stdout)
	case "maintenance cancel":
		return c.statusMaintenanceCancel(ctx, svc, args[1:], stdout)
	default:
		return fmt.Errorf("status: неизвестная операция %q\n%s", op, c.help)
	}
}

// statusShow печатает сводку так, как её видит клиент.
func (c command) statusShow(ctx context.Context, svc *adminhealth.Service, stdout io.Writer) error {
	resp, err := svc.GetPlatformStatus(ctx, adminport.GetPlatformStatusRequest{})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "state: %s\navailability_30d: %.5f\n", resp.State, resp.Availability30d); err != nil {
		return err
	}
	if m := resp.Maintenance; m != nil {
		if _, err := fmt.Fprintf(stdout, "maintenance: %s — %s critical_delivery_preserved=%t %s\n",
			m.From.UTC().Format(time.RFC3339), m.To.UTC().Format(time.RFC3339), m.CriticalDeliveryPreserved, m.Description); err != nil {
			return err
		}
	}
	for _, i := range resp.Incidents {
		resolved := "open"
		if i.ResolvedAt != nil {
			resolved = i.ResolvedAt.UTC().Format(time.RFC3339)
		}
		if _, err := fmt.Fprintf(stdout, "incident: %s %s %s — %s %s\n", i.IncidentID, i.Severity,
			i.StartedAt.UTC().Format(time.RFC3339), resolved, i.Summary); err != nil {
			return err
		}
	}
	return nil
}

func (c command) statusIncidentOpen(ctx context.Context, svc *adminhealth.Service, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("status incident open", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	severityArg := fs.String("severity", "", "уровень")
	impactArg := fs.String("impact", "", "влияние")
	summary := fs.String("summary", "", "текст для клиентов")
	startedArg := fs.String("started", "", "начало")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, c.help)
	}
	severity, err := admindomain.ParseSeverity(*severityArg)
	if err != nil {
		return apperr.Wrap(apperr.Invalid, err)
	}
	impact, err := admindomain.ParseImpact(*impactArg)
	if err != nil {
		return apperr.Wrap(apperr.Invalid, err)
	}
	started, err := optionalTime(*startedArg)
	if err != nil {
		return err
	}
	id, err := svc.OpenIncident(ctx, severity, impact, *summary, started)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "incident_id: %s\n", id)
	return err
}

func (c command) statusIncidentResolve(ctx context.Context, svc *adminhealth.Service, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("status incident resolve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	idArg := fs.String("id", "", "инцидент")
	atArg := fs.String("at", "", "момент завершения")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, c.help)
	}
	id, err := uuid.Parse(*idArg)
	if err != nil {
		return errors.New(c.help)
	}
	at, err := optionalTime(*atArg)
	if err != nil {
		return err
	}
	if err := svc.ResolveIncident(ctx, id, at); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "incident_id: %s\nresolved: true\n", id)
	return err
}

func (c command) statusMaintenanceAnnounce(ctx context.Context, svc *adminhealth.Service, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("status maintenance announce", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fromArg := fs.String("from", "", "начало окна")
	toArg := fs.String("to", "", "конец окна")
	description := fs.String("description", "", "описание для клиентов")
	noCritical := fs.Bool("no-critical-delivery", false, "доставка критических оповещений в окне не сохраняется")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, c.help)
	}
	from, err1 := time.Parse(time.RFC3339, *fromArg)
	to, err2 := time.Parse(time.RFC3339, *toArg)
	if err1 != nil || err2 != nil {
		return errors.New(c.help)
	}
	w, err := svc.AnnounceMaintenance(ctx, from, to, *description, !*noCritical)
	if err != nil {
		return err
	}
	// Засчитается ли окно в простой — видно сразу: дежурный, объявивший окно
	// позже чем за 72 часа или вне 02:00–06:00 МСК, узнаёт об этом здесь, а
	// не из доступности за месяц.
	_, err = fmt.Fprintf(stdout, "window_id: %s\ncounted_as_downtime: %t\n", w.ID, !w.Exempt())
	return err
}

func (c command) statusMaintenanceCancel(ctx context.Context, svc *adminhealth.Service, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("status maintenance cancel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	idArg := fs.String("id", "", "окно")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, c.help)
	}
	id, err := uuid.Parse(*idArg)
	if err != nil {
		return errors.New(c.help)
	}
	if err := svc.CancelMaintenance(ctx, id); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "window_id: %s\ncancelled: true\n", id)
	return err
}

// optionalTime — момент RFC 3339 либо нулевое время для пустой строки.
func optionalTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("ожидается момент RFC 3339 (2026-10-11T10:00:00Z): %q", s)
	}
	return t, nil
}
