package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigDefaultsAndEnvironment(t *testing.T) {
	t.Setenv("FMQ_PARTITIONS", "8")
	t.Setenv("FMQ_API_ADDR", "127.0.0.1:9090")
	t.Setenv("FMQ_API_KEY", "test-key")
	t.Setenv("FMQ_API_SECRET", "test-secret")
	cfg, err := loadConfig([]string{"forwardmq"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Partitions != 8 || cfg.APIAddr != "127.0.0.1:9090" ||
		cfg.RequestTimeoutMS != 10000 || cfg.MaxBodyBytes != 1<<20 ||
		!cfg.ESBStrictSSRF || cfg.SQLitePath != "./data/esb_config.db" {
		t.Fatalf("environment config=%+v", cfg)
	}
	if cfg.APIKeys["test-key"] != "test-secret" {
		t.Fatalf("API key was not loaded: %#v", cfg.APIKeys)
	}
}

func TestLoadConfigESBEnvironment(t *testing.T) {
	sqlitePath := filepath.Join(t.TempDir(), "config.db")
	webDir := filepath.Join(t.TempDir(), "dist")
	t.Setenv("ESB_LISTEN_ADDR", "127.0.0.1:8181")
	t.Setenv("ESB_SQLITE_PATH", sqlitePath)
	t.Setenv("ESB_MYSQL_DSN", "user:pass@tcp(localhost:3306)/esb")
	t.Setenv("ESB_WEB_DIR", webDir)
	t.Setenv("ESB_ADMIN_TOKEN", "admin-token")
	t.Setenv("ESB_REQUEST_TIMEOUT_MS", "15000")
	t.Setenv("ESB_MAX_BODY_BYTES", "2097152")
	t.Setenv("ESB_STRICT_SSRF", "false")
	t.Setenv("ESB_SSRF_ALLOWLIST", "10.32.6.17:8000")

	cfg, err := loadConfig([]string{"forwardmq"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIAddr != "127.0.0.1:8181" || cfg.SQLitePath != sqlitePath ||
		cfg.MySQLDSN != "user:pass@tcp(localhost:3306)/esb" || cfg.WebDir != webDir ||
		cfg.AdminToken != "admin-token" || cfg.RequestTimeoutMS != 15000 ||
		cfg.MaxBodyBytes != 2097152 || cfg.ESBStrictSSRF ||
		len(cfg.ESBSSRFAllowlist) != 1 {
		t.Fatalf("ESB environment config=%+v", cfg)
	}
	if _, ok := cfg.ESBSSRFAllowlist["10.32.6.17:8000"]; !ok {
		t.Fatalf("SSRF allowlist was not loaded: %#v", cfg.ESBSSRFAllowlist)
	}
}

func TestLoadConfigRejectsInvalidESBEnvironment(t *testing.T) {
	for _, test := range []struct {
		name  string
		key   string
		value string
	}{
		{name: "request timeout", key: "ESB_REQUEST_TIMEOUT_MS", value: "not-an-int"},
		{name: "body limit", key: "ESB_MAX_BODY_BYTES", value: "not-an-int"},
		{name: "strict SSRF", key: "ESB_STRICT_SSRF", value: "not-a-bool"},
		{name: "SSRF allowlist", key: "ESB_SSRF_ALLOWLIST", value: "10.32.6.17"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("ESB_REQUEST_TIMEOUT_MS", "10000")
			t.Setenv("ESB_MAX_BODY_BYTES", "1048576")
			t.Setenv("ESB_STRICT_SSRF", "true")
			t.Setenv(test.key, test.value)
			if _, err := loadConfig([]string{"forwardmq"}); err == nil {
				t.Fatalf("loadConfig accepted invalid %s", test.key)
			}
		})
	}
}

func TestRuntimeHandlerRoutesESBAdminAndLegacyEndpoints(t *testing.T) {
	marker := func(value string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(value))
		})
	}
	handler := newHTTPHandler(marker("sync"), marker("admin"), marker("legacy"))
	for _, test := range []struct {
		path string
		want string
	}{
		{path: "/Esb/Service/A", want: "sync"},
		{path: "/api/systems", want: "admin"},
		{path: "/healthz", want: "admin"},
		{path: "/v1/messages", want: "legacy"},
		{path: "/readyz", want: "legacy"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		if response.Body.String() != test.want {
			t.Errorf("%s response=%q, want %q", test.path, response.Body.String(), test.want)
		}
	}

	metrics := httptest.NewRecorder()
	handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), "legacy") ||
		!strings.Contains(metrics.Body.String(), "# TYPE esb_forward_total counter") {
		t.Fatalf("metrics handler did not combine legacy and ESB families: %s", metrics.Body.String())
	}
}

func TestLoadConfigYAMLAndEnvironmentPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forwardmq.yaml")
	data := []byte("fmq_partitions: 4\nfmq_queue_capacity: 2000\nfmq_api_addr: ':7070'\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FMQ_PARTITIONS", "12")
	cfg, err := loadConfig([]string{"forwardmq", "-config", path})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Partitions != 12 || cfg.QueueCapacity != 2000 || cfg.APIAddr != ":7070" {
		t.Fatalf("YAML/env config=%+v", cfg)
	}
}

func TestLoadConfigYAMLAPIKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forwardmq.yaml")
	data := []byte("fmq_api_keys:\n  producer: long-secret\n  operator: another-secret\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig([]string{"forwardmq", "-config", path})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKeys["producer"] != "long-secret" || cfg.APIKeys["operator"] != "another-secret" {
		t.Fatalf("YAML API keys=%#v", cfg.APIKeys)
	}
}
