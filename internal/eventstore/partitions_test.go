package eventstore

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func writeBrokerYAML(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "broker.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_CONFIG_FILE", path)
}

func writeCACert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadSettingsReadsFileAndEnvironment(t *testing.T) {
	writeBrokerYAML(t, "broker:\n  type: postgres\n  postgres:\n    sslmode: verify-full\n"+
		"    ca_cert_file: "+writeCACert(t)+"\n")
	t.Setenv("BROKER_POSTGRES_HOST", "db.example.com")
	t.Setenv("BROKER_POSTGRES_PORT", "6543")
	t.Setenv("BROKER_POSTGRES_DATABASE", "event_store")
	t.Setenv("BROKER_POSTGRES_USER", "event_store_migrate")
	t.Setenv("BROKER_POSTGRES_PASSWORD", "p@ss w/'quote")

	s, err := loadSettings(os.Executable)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	cfg, err := pgx.ParseConfig(s.connString())
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Host != "db.example.com" || cfg.Port != 6543 || cfg.Database != "event_store" ||
		cfg.User != "event_store_migrate" || cfg.Password != "p@ss w/'quote" {
		t.Errorf("parsed config = host %q port %d db %q user %q password %q",
			cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password)
	}
	if cfg.TLSConfig == nil {
		t.Error("verify-full produced no TLS config")
	}
}

func TestLoadSettingsBesideExecutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broker.yaml")
	if err := os.WriteFile(path, []byte("broker:\n  postgres:\n    host: db.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_CONFIG_FILE", "")
	t.Setenv("BROKER_POSTGRES_HOST", "")

	s, err := loadSettings(func() (string, error) {
		return filepath.Join(dir, "sentinel"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Host != "db.example.com" {
		t.Error("expected host from broker.yaml beside the executable")
	}
}

func TestSettingsDefaults(t *testing.T) {
	writeBrokerYAML(t, "broker:\n  type: postgres\n  postgres:\n    sslmode: disable\n")
	t.Setenv("BROKER_POSTGRES_HOST", "localhost")
	t.Setenv("BROKER_POSTGRES_DATABASE", "event_store")
	t.Setenv("BROKER_POSTGRES_USER", "event_store_migrate")

	s, err := loadSettings(os.Executable)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	cfg, err := pgx.ParseConfig(s.connString())
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Port != 5432 {
		t.Errorf("port = %d, want 5432", cfg.Port)
	}
	if cfg.TLSConfig != nil {
		t.Error("sslmode=disable produced a TLS config")
	}
}

func TestCreatePartitionsInvalidSettings(t *testing.T) {
	writeBrokerYAML(t, "broker:\n  postgres:\n    sslmode: invalid\n")
	t.Setenv("BROKER_POSTGRES_HOST", "db.example.com")
	t.Setenv("BROKER_POSTGRES_USER", "migrate")
	t.Setenv("BROKER_POSTGRES_PASSWORD", "test-marker")

	err := CreatePartitions(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "sslmode") {
		t.Fatal("expected a connection error identifying sslmode")
	}
	if strings.Contains(err.Error(), "test-marker") {
		t.Fatal("connection error contains the password")
	}
}
