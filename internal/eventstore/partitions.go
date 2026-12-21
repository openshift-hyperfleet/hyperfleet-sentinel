// Package eventstore prepares the PostgreSQL event_store for a Sentinel deployment.
package eventstore

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/viper"

	"github.com/openshift-hyperfleet/hyperfleet-broker/broker"
)

const maintenanceTimeout = time.Minute

// connectionKeys are the broker.postgres settings needed to reach the database,
// read the way the broker library reads them: broker.yaml, then BROKER_POSTGRES_*.
var connectionKeys = []string{
	"broker.postgres.host", "broker.postgres.port",
	"broker.postgres.database", "broker.postgres.user",
	"broker.postgres.password", "broker.postgres.sslmode",
	"broker.postgres.ca_cert_file",
}

type settings struct {
	Host       string `mapstructure:"host"`
	Database   string `mapstructure:"database"`
	User       string `mapstructure:"user"`
	Password   string `mapstructure:"password"`
	SSLMode    string `mapstructure:"sslmode"`
	CACertFile string `mapstructure:"ca_cert_file"`
	Port       int    `mapstructure:"port"`
}

// CreatePartitions runs the broker's maintenance routine once, which creates
// today's and tomorrow's event log partitions. The broker only runs it from
// subscribers, so without this a fresh install cannot publish until an adapter starts.
// It drops no partitions. It must run after broker.MigrateEventStore, under the
// event_store_migrate credential.
func CreatePartitions(ctx context.Context, log *slog.Logger) error {
	s, err := loadSettings(os.Executable)
	if err != nil {
		return err
	}
	connCfg, err := pgx.ParseConfig(s.connString())
	if err != nil {
		return fmt.Errorf("invalid event_store connection settings: %w", err)
	}

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, maintenanceTimeout)
		defer cancel()
	}
	conn, err := pgx.ConnectConfig(ctx, connCfg)
	if err != nil {
		return fmt.Errorf("failed to connect to postgres: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			log.ErrorContext(ctx, "failed to close event_store connection", "error", closeErr)
		}
	}()

	// Serialize first installs even on the 0002 routine. NULL leaves expiration to subscribers.
	if _, err := conn.Exec(ctx, `
		SELECT event_store.broker_maintenance(NULL)
		FROM pg_advisory_xact_lock('event_store.broker_events'::regclass::bigint)`); err != nil {
		return fmt.Errorf("failed to run event_store.broker_maintenance: %w", err)
	}
	log.InfoContext(ctx, "event_store partitions created for today and tomorrow")
	return nil
}

func loadSettings(executable func() (string, error)) (*settings, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	if file := os.Getenv("BROKER_CONFIG_FILE"); file != "" {
		v.SetConfigFile(file)
	} else if exe, err := executable(); err == nil {
		v.SetConfigFile(filepath.Join(filepath.Dir(exe), "broker.yaml"))
	}
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	for _, key := range connectionKeys {
		if err := v.BindEnv(key); err != nil {
			return nil, fmt.Errorf("failed to bind %s to its environment variable: %w", key, err)
		}
	}
	if err := v.ReadInConfig(); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("error reading broker config file: %w", err)
	}

	// Unmarshal the whole tree: UnmarshalKey skips env-bound subkeys of a nested key.
	var cfg struct {
		Broker struct {
			Postgres settings `mapstructure:"postgres"`
		} `mapstructure:"broker"`
	}
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("error unmarshaling broker config: %w", err)
	}
	return &cfg.Broker.Postgres, nil
}

// connString builds a URL so pgx escapes every value.
func (s *settings) connString() string {
	port := s.Port
	if port <= 0 {
		port = broker.DefaultEventLogPort
	}
	q := url.Values{}
	q.Set("sslmode", s.SSLMode)
	if s.CACertFile != "" {
		q.Set("sslrootcert", s.CACertFile)
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(s.User, s.Password),
		Host:     net.JoinHostPort(s.Host, strconv.Itoa(port)),
		Path:     "/" + s.Database,
		RawQuery: q.Encode(),
	}
	return u.String()
}
