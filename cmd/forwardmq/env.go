package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func envString(name string, target *string) {
	if value, ok := os.LookupEnv(name); ok {
		*target = strings.TrimSpace(value)
	}
}

func envInt(name string, target *int) {
	if value, ok := os.LookupEnv(name); ok {
		if parsed, err := strconv.Atoi(value); err == nil {
			*target = parsed
		}
	}
}

func envInt32(name string, target *int32) {
	if value, ok := os.LookupEnv(name); ok {
		if parsed, err := strconv.ParseInt(value, 10, 32); err == nil {
			*target = int32(parsed)
		}
	}
}

func envIntStrict(name string, target *int) error {
	value, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return fmt.Errorf("invalid %s: %w", name, err)
	}
	*target = parsed
	return nil
}

func envInt64Strict(name string, target *int64) error {
	value, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}
	parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid %s: %w", name, err)
	}
	*target = parsed
	return nil
}

func envBool(name string, target *bool) {
	if value, ok := os.LookupEnv(name); ok {
		if parsed, err := strconv.ParseBool(strings.TrimSpace(value)); err == nil {
			*target = parsed
		}
	}
}

func parseAPIKeys(value string) map[string]string {
	keys := make(map[string]string)
	for _, item := range strings.Split(value, ",") {
		parts := strings.SplitN(strings.TrimSpace(item), ":", 2)
		if len(parts) == 2 && parts[0] != "" {
			keys[parts[0]] = parts[1]
		}
	}
	return keys
}

func parseYAMLConfig(data []byte, cfg *appConfig) error {
	lines := strings.Split(string(data), "\n")
	inAPIKeys := false
	for lineNumber, raw := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "- ") {
			return fmt.Errorf("line %d: YAML sequences are not supported", lineNumber+1)
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return fmt.Errorf("line %d: expected key: value", lineNumber+1)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
			if inAPIKeys && key != "" {
				parsed, err := parseScalar(value)
				if err != nil {
					return fmt.Errorf("line %d: %w", lineNumber+1, err)
				}
				if cfg.APIKeys == nil {
					cfg.APIKeys = make(map[string]string)
				}
				cfg.APIKeys[key] = parsed
				continue
			}
			return fmt.Errorf("line %d: unexpected indented key %q", lineNumber+1, key)
		}
		inAPIKeys = false
		if key == "fmq_api_keys" {
			inAPIKeys = true
			if strings.TrimSpace(value) != "" {
				return fmt.Errorf("line %d: fmq_api_keys must be a mapping", lineNumber+1)
			}
			if cfg.APIKeys == nil {
				cfg.APIKeys = make(map[string]string)
			}
			continue
		}
		parsed, err := parseScalar(value)
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNumber+1, err)
		}
		switch key {
		case "fmq_partitions":
			cfg.Partitions, err = parseIntScalar(parsed)
		case "fmq_queue_capacity":
			cfg.QueueCapacity, err = parseIntScalar(parsed)
		case "fmq_wal_dir":
			cfg.WALDir = parsed
		case "fmq_wal_segment_mb":
			cfg.WALSegmentMB, err = parseIntScalar(parsed)
		case "fmq_wal_batch_size":
			cfg.WALBatchSize, err = parseIntScalar(parsed)
		case "fmq_wal_flush_interval_ms":
			cfg.WALFlushIntervalMS, err = parseIntScalar(parsed)
		case "fmq_api_addr":
			cfg.APIAddr = parsed
		case "fmq_global_qps":
			cfg.GlobalQPS, err = parseIntScalar(parsed)
		case "fmq_tenant_qps":
			cfg.TenantQPS, err = parseIntScalar(parsed)
		case "fmq_workers":
			cfg.Workers, err = parseIntScalar(parsed)
		case "fmq_host_concurrency":
			cfg.HostConcurrency, err = parseIntScalar(parsed)
		case "fmq_host_qps":
			cfg.HostQPS, err = parseIntScalar(parsed)
		case "fmq_strict_ssrf":
			cfg.StrictSSRF, err = parseBoolScalar(parsed)
		case "fmq_max_attempts":
			parsedInt, parseErr := parseIntScalar(parsed)
			cfg.MaxAttempts = int32(parsedInt)
			err = parseErr
		case "fmq_http_connect_timeout_ms":
			cfg.ConnectTimeoutMS, err = parseIntScalar(parsed)
		case "fmq_http_header_timeout_ms":
			cfg.HeaderTimeoutMS, err = parseIntScalar(parsed)
		case "fmq_http_total_timeout_ms":
			cfg.TotalTimeoutMS, err = parseIntScalar(parsed)
		case "fmq_shutdown_timeout_ms":
			cfg.ShutdownTimeoutMS, err = parseIntScalar(parsed)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("line %d: invalid value for %s", lineNumber+1, key)
		}
	}
	return nil
}

func parseScalar(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, "#") {
		return "", nil
	}
	if (strings.HasPrefix(value, "\"") && strings.HasSuffix(value, "\"")) ||
		(strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'")) {
		return value[1 : len(value)-1], nil
	}
	if comment := strings.Index(value, " #"); comment >= 0 {
		value = strings.TrimSpace(value[:comment])
	}
	return value, nil
}

func parseIntScalar(value string) (int, error) {
	return strconv.Atoi(value)
}

func parseBoolScalar(value string) (bool, error) {
	return strconv.ParseBool(strings.TrimSpace(value))
}
