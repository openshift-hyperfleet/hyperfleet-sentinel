package main

import (
	"fmt"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/openshift-hyperfleet/hyperfleet-broker/broker"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/config"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/eventstore"
)

func newMigrateCommand() *cobra.Command {
	var configFile string

	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply the PostgreSQL event_store migrations and create the first partitions",
		Long: `Apply the event_store schema migrations required by the PostgreSQL broker backend,
then run the maintenance routine once to create today's and tomorrow's event log partitions.
The broker reads its connection settings from BROKER_CONFIG_FILE and the
BROKER_POSTGRES_* environment variables; the configured user must be event_store_migrate.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadConfig(configFile, cmd.Flags())
			if err != nil {
				return fmt.Errorf("failed to load sentinel config: %w", err)
			}
			if err := initLogging(&cfg.Log); err != nil {
				return fmt.Errorf("failed to initialize logging: %w", err)
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()

			if err := broker.MigrateEventStore(ctx, slog.Default()); err != nil {
				return fmt.Errorf("failed to migrate event_store: %w", err)
			}
			if err := eventstore.CreatePartitions(ctx, slog.Default()); err != nil {
				return fmt.Errorf("failed to create event_store partitions: %w", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Path to configuration file (YAML)")

	return cmd
}
