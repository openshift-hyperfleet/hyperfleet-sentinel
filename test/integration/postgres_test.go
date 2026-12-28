//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/openshift-hyperfleet/hyperfleet-broker/broker"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/client"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/eventstore"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/health"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/metrics"
	"github.com/openshift-hyperfleet/hyperfleet-sentinel/internal/sentinel"
)

const (
	eventStoreDB        = "event_store"
	eventStoreAppRole   = "event_store_app"
	eventStoreMigrate   = "event_store_migrate"
	postgresLoopbackIP  = "127.0.0.1"
	postgresTestTopic   = "sentinel-postgres-test"
	postgresStartupWait = 90 * time.Second
)

// startEventStorePostgres starts PostgreSQL with the event_store database and
// roles, on a host port that stays the same across a stop and start.
func startEventStorePostgres(ctx context.Context, t *testing.T) (testcontainers.Container, string) {
	t.Helper()

	listener, err := net.Listen("tcp", net.JoinHostPort(postgresLoopbackIP, "0"))
	if err != nil {
		t.Fatalf("failed to reserve a host port: %v", err)
	}
	hostPort := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatalf("failed to release the host port: %v", err)
	}

	rolesSQL, err := filepath.Abs(filepath.Join("testdata", "event_store_roles.sql"))
	if err != nil {
		t.Fatal(err)
	}

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "postgres:16-alpine",
			ExposedPorts: []string{"5432/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.PortBindings = network.PortMap{
					network.MustParsePort("5432/tcp"): {{HostIP: netip.MustParseAddr(postgresLoopbackIP), HostPort: hostPort}},
				}
			},
			Env: map[string]string{
				"POSTGRES_USER":     "postgres",
				"POSTGRES_PASSWORD": "postgres",
				"POSTGRES_DB":       eventStoreDB,
			},
			Files: []testcontainers.ContainerFile{{
				HostFilePath:      rolesSQL,
				ContainerFilePath: "/docker-entrypoint-initdb.d/roles.sql",
				FileMode:          0o644,
			}},
			WaitingFor: wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(postgresStartupWait),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("failed to start PostgreSQL: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := container.Terminate(cleanupCtx); err != nil {
			t.Logf("failed to terminate PostgreSQL: %v", err)
		}
	})
	return container, hostPort
}

// useEventStoreBrokerConfig points the broker at the container the way the
// chart does: a broker.yaml with the non-secret settings and BROKER_POSTGRES_*
// variables for the connection.
func useEventStoreBrokerConfig(t *testing.T, port string) {
	t.Helper()

	brokerYAML := filepath.Join(t.TempDir(), "broker.yaml")
	content := "broker:\n  type: postgres\n  postgres:\n    sslmode: disable\n"
	if err := os.WriteFile(brokerYAML, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_CONFIG_FILE", brokerYAML)
	t.Setenv("BROKER_POSTGRES_DEV_OPT_DOWN", "true")
	t.Setenv("BROKER_POSTGRES_HOST", postgresLoopbackIP)
	t.Setenv("BROKER_POSTGRES_PORT", port)
	t.Setenv("BROKER_POSTGRES_DATABASE", eventStoreDB)
}

func useEventStoreCredential(t *testing.T, role string) {
	t.Helper()
	t.Setenv("BROKER_POSTGRES_USER", role)
	t.Setenv("BROKER_POSTGRES_PASSWORD", role)
}

func TestIntegration_PostgresBroker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	container, port := startEventStorePostgres(ctx, t)
	useEventStoreBrokerConfig(t, port)

	t.Run("migration runs only under event_store_migrate and is repeatable", func(t *testing.T) {
		useEventStoreCredential(t, eventStoreAppRole)
		if err := broker.MigrateEventStore(ctx, slog.Default()); err == nil {
			t.Fatal("migration succeeded as event_store_app, want an error")
		}

		useEventStoreCredential(t, eventStoreMigrate)
		if err := broker.MigrateEventStore(ctx, slog.Default()); err != nil {
			t.Fatalf("first migration failed: %v", err)
		}
		if err := broker.MigrateEventStore(ctx, slog.Default()); err != nil {
			t.Fatalf("second migration failed: %v", err)
		}
	})

	t.Run("migrate creates today's and tomorrow's partitions and drops none", func(t *testing.T) {
		useEventStoreCredential(t, eventStoreMigrate)

		// Even a century-long retention window would delete this partition.
		day := time.Now().UTC().AddDate(-101, 0, 0)
		oldPartition := "broker_events_" + day.Format("20060102")
		migrateConn, err := pgx.Connect(ctx, "postgres://"+eventStoreMigrate+":"+eventStoreMigrate+"@"+
			net.JoinHostPort(postgresLoopbackIP, port)+"/"+eventStoreDB+"?sslmode=disable")
		if err != nil {
			t.Fatalf("failed to connect as %s: %v", eventStoreMigrate, err)
		}
		_, err = migrateConn.Exec(ctx, "CREATE TABLE event_store."+oldPartition+
			" PARTITION OF event_store.broker_events FOR VALUES FROM ('"+day.Format("2006-01-02")+
			"') TO ('"+day.AddDate(0, 0, 1).Format("2006-01-02")+"')")
		_ = migrateConn.Close(ctx)
		if err != nil {
			t.Fatalf("failed to create %s: %v", oldPartition, err)
		}

		results := make(chan error, 2)
		for range cap(results) {
			go func() { results <- eventstore.CreatePartitions(ctx, slog.Default()) }()
		}
		for range cap(results) {
			if err := <-results; err != nil {
				t.Errorf("concurrent CreatePartitions failed: %v", err)
			}
		}
		if err := eventstore.CreatePartitions(ctx, slog.Default()); err != nil {
			t.Fatalf("repeat CreatePartitions failed: %v", err)
		}

		conn, err := pgx.Connect(ctx, "postgres://postgres:postgres@"+net.JoinHostPort(postgresLoopbackIP, port)+"/"+eventStoreDB+"?sslmode=disable")
		if err != nil {
			t.Fatalf("failed to connect as postgres: %v", err)
		}
		defer conn.Close(ctx)
		today := time.Now().UTC()
		for _, partition := range []string{
			"event_store.broker_events_" + today.Format("20060102"),
			"event_store.broker_events_" + today.AddDate(0, 0, 1).Format("20060102"),
			"event_store." + oldPartition,
		} {
			var exists bool
			if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, partition).Scan(&exists); err != nil {
				t.Fatalf("failed to look up %s: %v", partition, err)
			}
			if !exists {
				t.Errorf("%s does not exist after CreatePartitions", partition)
			}
		}
	})

	useEventStoreCredential(t, eventStoreAppRole)

	registry := prometheus.NewRegistry()
	brokerMetrics := broker.NewMetricsRecorder("sentinel", "test", registry)

	pub, err := broker.NewPublisher(slog.Default(), brokerMetrics)
	if err != nil {
		t.Fatalf("NewPublisher failed: %v", err)
	}
	defer pub.Close()

	received := make(chan string, 16)
	sub, err := broker.NewSubscriber(slog.Default(), "adapter", broker.NewMetricsRecorder("adapter", "test", prometheus.NewRegistry()))
	if err != nil {
		t.Fatalf("NewSubscriber failed: %v", err)
	}
	defer sub.Close()
	err = sub.Subscribe(ctx, postgresTestTopic, func(_ context.Context, evt *event.Event) error {
		select {
		case received <- evt.ID():
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := createMockClusterList([]map[string]interface{}{
			createMockCluster("cluster-1", 2, 2, true, now.Add(-31*time.Minute)),
		})
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("failed to encode response: %v", err)
		}
	}))
	defer server.Close()

	hyperfleetClient, err := client.NewHyperFleetClient(
		server.URL, 10*time.Second, "test-sentinel", "test", client.DefaultPageSize, "", "", 0)
	if err != nil {
		t.Fatalf("failed to create HyperFleet client: %v", err)
	}
	metrics.NewSentinelMetrics(prometheus.NewRegistry(), "test")

	cfg := newTestSentinelConfig()
	cfg.Clients.Broker.Topic = postgresTestTopic
	s, err := sentinel.NewSentinel(cfg, hyperfleetClient, newTestDecisionEngine(t), pub)
	if err != nil {
		t.Fatalf("NewSentinel failed: %v", err)
	}

	sentinelCtx, stopSentinel := context.WithCancel(ctx)
	defer stopSentinel()
	go func() {
		if err := s.Start(sentinelCtx); err != nil && sentinelCtx.Err() == nil {
			t.Errorf("Sentinel failed: %v", err)
		}
	}()

	t.Run("sentinel publishes over postgres and the subscriber receives", func(t *testing.T) {
		select {
		case <-received:
		case <-time.After(30 * time.Second):
			t.Fatal("no event received over the postgres backend within 30s")
		}

		// The publisher counts after the commit that the subscriber already saw.
		deadline := time.Now().Add(10 * time.Second)
		for publishedCount(registry, postgresTestTopic) < 1 {
			if time.Now().After(deadline) {
				t.Fatal("hyperfleet_broker_messages_published_total{broker_type=postgres} stayed below 1 within 10s")
			}
			time.Sleep(100 * time.Millisecond)
		}
	})

	t.Run("readyz follows the PostgreSQL backend", func(t *testing.T) {
		readiness := health.NewReadinessChecker()
		readiness.AddCheck("broker", func() error { return pub.Health(ctx) })
		readiness.SetReady(true)
		handler := readiness.ReadyzHandler()

		if got := readyzStatus(handler); got != http.StatusOK {
			t.Fatalf("readyz with PostgreSQL up = %d, want %d", got, http.StatusOK)
		}

		stopTimeout := 10 * time.Second
		if err := container.Stop(ctx, &stopTimeout); err != nil {
			t.Fatalf("failed to stop PostgreSQL: %v", err)
		}
		if got := readyzStatus(handler); got != http.StatusServiceUnavailable {
			t.Errorf("readyz with PostgreSQL down = %d, want %d", got, http.StatusServiceUnavailable)
		}

		if err := container.Start(ctx); err != nil {
			t.Fatalf("failed to start PostgreSQL: %v", err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for readyzStatus(handler) != http.StatusOK {
			if time.Now().After(deadline) {
				t.Fatal("readyz did not return to 200 within 30s after PostgreSQL restarted")
			}
			time.Sleep(500 * time.Millisecond)
		}
	})
}

func TestIntegration_PostgresMissedRotation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	_, port := startEventStorePostgres(ctx, t)
	useEventStoreBrokerConfig(t, port)
	useEventStoreCredential(t, eventStoreMigrate)
	if err := broker.MigrateEventStore(ctx, slog.Default()); err != nil {
		t.Fatal(err)
	}

	useEventStoreCredential(t, eventStoreAppRole)
	registry := prometheus.NewRegistry()
	pub, err := broker.NewPublisher(slog.Default(), broker.NewMetricsRecorder("sentinel", "test", registry))
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	useEventStoreCredential(t, eventStoreMigrate)

	// The next request marks completion of the preceding publish attempt.
	polls := make(chan struct{})
	resume := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case polls <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
		response := createMockClusterList([]map[string]interface{}{
			createMockCluster("cluster-1", 2, 2, true, time.Now().Add(-31*time.Minute)),
		})
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode cluster: %v", err)
		}
	}))
	defer server.Close()

	api, err := client.NewHyperFleetClient(server.URL, 10*time.Second, "test-sentinel", "test", client.DefaultPageSize, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := newTestSentinelConfig()
	cfg.Clients.Broker.Topic = postgresTestTopic
	m := metrics.NewSentinelMetrics(prometheus.NewRegistry(), "test")
	failures := m.BrokerErrors.WithLabelValues(cfg.ResourceType, metrics.GetResourceSelectorLabel(cfg.ResourceSelector), "publish_error")
	before := testutil.ToFloat64(failures)
	s, err := sentinel.NewSentinel(cfg, api, newTestDecisionEngine(t), pub)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Start(runCtx); err != nil && runCtx.Err() == nil {
			t.Errorf("Sentinel failed: %v", err)
		}
	}()
	defer func() { stop(); <-done }()

	nextPoll := func() {
		t.Helper()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-done:
			t.Fatal("Sentinel stopped before recovery")
		case <-polls:
		}
	}
	// Answers one poll and leaves the next one blocked, so each call is one publish attempt.
	publishOnce := func() {
		t.Helper()
		select {
		case resume <- struct{}{}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		nextPoll()
	}
	nextPoll()
	for range 2 {
		publishOnce()
	}
	if got := testutil.ToFloat64(failures) - before; got != 2 {
		t.Fatalf("publish errors before recovery = %v, want 2", got)
	}
	if err := eventstore.CreatePartitions(ctx, slog.Default()); err != nil {
		t.Fatal(err)
	}
	publishOnce()
	if got := publishedCount(registry, postgresTestTopic); got != 1 {
		t.Fatalf("published after recovery = %v, want 1", got)
	}
}

func readyzStatus(handler http.HandlerFunc) int {
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code
}

// publishedCount returns hyperfleet_broker_messages_published_total for the postgres backend, or 0 when absent.
func publishedCount(registry *prometheus.Registry, topic string) float64 {
	families, err := registry.Gather()
	if err != nil {
		return 0
	}
	for _, family := range families {
		if family.GetName() != "hyperfleet_broker_messages_published_total" {
			continue
		}
		for _, m := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["broker_type"] == "postgres" && labels["topic"] == topic {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}
