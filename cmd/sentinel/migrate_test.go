package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const migrateTestSentinelConfig = `sentinel:
  name: migrate-test
clients:
  hyperfleet_api:
    base_url: http://api.example.com
resource_type: clusters
message_data:
  id: "resource.id"
`

func TestMigrateCommand(t *testing.T) {
	tests := []struct {
		name         string
		sentinelYAML string
		brokerYAML   string
		wantErr      string
	}{
		{
			name:         "rejects a broker type other than postgres",
			sentinelYAML: migrateTestSentinelConfig,
			brokerYAML:   "broker:\n  type: rabbitmq\n  rabbitmq:\n    url: amqp://localhost:5672/\n",
			wantErr:      `failed to migrate event_store: event_store migrations require broker.type "postgres"`,
		},
		{
			name:         "fails when the sentinel config is invalid",
			sentinelYAML: "sentinel: [",
			brokerYAML:   "broker:\n  type: postgres\n",
			wantErr:      "failed to load sentinel config:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			sentinelPath := filepath.Join(dir, "config.yaml")
			brokerPath := filepath.Join(dir, "broker.yaml")
			if err := os.WriteFile(sentinelPath, []byte(tt.sentinelYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(brokerPath, []byte(tt.brokerYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BROKER_CONFIG_FILE", brokerPath)

			cmd := newMigrateCommand()
			cmd.SetArgs([]string{"--config", sentinelPath})
			err := cmd.Execute()
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
