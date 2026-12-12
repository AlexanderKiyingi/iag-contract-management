package main

import (
	"context"
	"log/slog"
	"os"
	"strings"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/alvor-technologies/iag-contract-management/internal/consumer"
	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// startProcurementOutcomeConsumer records procurement's decisions on
// governance requisitions (see internal/consumer). It runs whenever
// KAFKA_BROKERS is set, independent of EVENT_BUS_ENABLED (which only gates
// publishing); PROCUREMENT_OUTCOME_CONSUMER_ENABLED=false turns it off.
func startProcurementOutcomeConsumer(ctx context.Context, pg *persistence.Postgres, bus *events.Bus) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PROCUREMENT_OUTCOME_CONSUMER_ENABLED")), "false") {
		slog.Info("procurement outcome consumer disabled")
		return
	}
	brokers := events.ParseBrokers(os.Getenv("KAFKA_BROKERS"))
	if len(brokers) == 0 {
		slog.Warn("KAFKA_BROKERS unset — procurement outcome consumer not started; governance requisitions will stay awaiting procurement approval")
		return
	}
	store := persistence.NewGovStore(pg.Pool)
	h := &consumer.Handler{
		Store:            store,
		Suppliers:        store,
		DefaultRecipient: events.DefaultNotifyRecipient,
	}
	if bus.Enabled() {
		h.Notify = bus
	}
	c, err := platformevents.NewConsumer(platformevents.ConsumerConfig{
		Brokers: brokers,
		Topic:   events.TopicCommercial,
		GroupID: consumer.GroupID,
		Handler: h,
		Dedupe:  platformevents.PostgresDedupe(pg.Pool, "contracts.processed_events"),
	})
	if err != nil {
		slog.Error("procurement outcome consumer", "error", err)
		return
	}
	go func() {
		defer func() { _ = c.Close() }()
		if err := c.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("procurement outcome consumer stopped", "error", err)
		}
	}()
	slog.Info("procurement outcome consumer started", "topic", events.TopicCommercial, "group", consumer.GroupID)
}
