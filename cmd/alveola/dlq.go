package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/kafka"
)

// dlqUsage — справка подкоманды dlq.
const dlqUsage = "использование: alveola dlq replay --topic <топик> --from <RFC 3339> --to <RFC 3339> [--consumer <потребитель>] [--rate <записей в секунду>] [--apply]"

// dlq — переигрывание очереди неразобранных (13-runbook.md, раздел 4.10):
// записи с replayable = true за явно указанное окно возвращаются в исходный
// топик. Без --apply только подсчёт: сначала дежурный видит, сколько и чего
// вернётся. Выполняется после устранения причины отказа, иначе записи снова
// попадут в очередь.
func dlq(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "replay" {
		return errors.New(dlqUsage)
	}
	o, err := parseReplay(args[1:])
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.Bus.Driver != "kafka" {
		return errors.New("dlq replay: очереди на топиках есть только при bus.driver=kafka; на внутрипроцессной шине записи в platform.failed_messages (13-runbook.md, раздел 4.10)")
	}
	if o.Connection, err = kafkaOptions(cfg); err != nil {
		return err
	}
	res, err := kafka.Replay(ctx, o)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "dlq: %s: в окне %d, подлежит %d, возвращено %d; не переигрываются %d, другой потребитель %d\n",
		res.Topic, res.Seen, res.Eligible, res.Replayed, res.NotReplayable, res.OtherConsumer)
	return err
}

// parseReplay разбирает аргументы dlq replay.
func parseReplay(args []string) (kafka.ReplayOptions, error) {
	var o kafka.ReplayOptions
	fs := flag.NewFlagSet("dlq replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.Topic, "topic", "", "исходный топик")
	from := fs.String("from", "", "начало окна по моменту отказа, RFC 3339")
	to := fs.String("to", "", "конец окна, не включается, RFC 3339")
	fs.StringVar(&o.Consumer, "consumer", "", "только отказы этого потребителя")
	fs.IntVar(&o.Rate, "rate", kafka.DefaultReplayRate, "записей в секунду")
	fs.BoolVar(&o.Apply, "apply", false, "выполнить; без флага — только подсчёт")
	if err := fs.Parse(args); err != nil {
		return o, fmt.Errorf("dlq replay: %w\n%s", err, dlqUsage)
	}
	if o.Topic == "" {
		return o, fmt.Errorf("dlq replay: --topic обязателен\n%s", dlqUsage)
	}
	if o.Rate <= 0 {
		return o, errors.New("dlq replay: --rate: нужно положительное число")
	}
	var err error
	if o.From, err = time.Parse(time.RFC3339, *from); err != nil {
		return o, fmt.Errorf("dlq replay: --from: %w", err)
	}
	if o.To, err = time.Parse(time.RFC3339, *to); err != nil {
		return o, fmt.Errorf("dlq replay: --to: %w", err)
	}
	if !o.From.Before(o.To) {
		return o, errors.New("dlq replay: --from должен быть раньше --to")
	}
	return o, nil
}
