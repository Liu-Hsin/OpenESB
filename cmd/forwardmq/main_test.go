package main

import (
	"os"
	"path/filepath"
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
	if cfg.Partitions != 8 || cfg.APIAddr != "127.0.0.1:9090" {
		t.Fatalf("environment config=%+v", cfg)
	}
	if cfg.APIKeys["test-key"] != "test-secret" {
		t.Fatalf("API key was not loaded: %#v", cfg.APIKeys)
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
