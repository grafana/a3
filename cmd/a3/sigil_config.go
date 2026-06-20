package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const sigilShutdownTimeout = 5 * time.Second

type sigilRuntimeConfig struct {
	Enabled       bool
	Endpoint      string
	Protocol      string
	Insecure      bool
	InsecureSet   bool
	AuthMode      string
	TenantID      string
	BearerToken   string
	BasicUser     string
	BasicPassword string

	CapturePromptInput bool
}

type sigilShutdownFunc func(context.Context) error

func sigilRuntimeConfigFromEnv(lookup func(string) (string, bool)) (sigilRuntimeConfig, error) {
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}

	var cfg sigilRuntimeConfig
	enabledRaw, ok := lookup("A3_SIGIL_ENABLED")
	if !ok || strings.TrimSpace(enabledRaw) == "" {
		return cfg, nil
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(enabledRaw))
	if err != nil {
		return cfg, fmt.Errorf("parse A3_SIGIL_ENABLED: %w", err)
	}
	if !enabled {
		return cfg, nil
	}
	cfg.Enabled = true

	cfg.Endpoint = envTrimmed(lookup, "A3_SIGIL_ENDPOINT")
	cfg.Protocol = strings.ToLower(envTrimmed(lookup, "A3_SIGIL_PROTOCOL"))
	if cfg.Protocol != "" && cfg.Protocol != "grpc" && cfg.Protocol != "http" && cfg.Protocol != "none" {
		return cfg, fmt.Errorf("unsupported A3_SIGIL_PROTOCOL %q (want grpc, http, or none)", cfg.Protocol)
	}

	if insecureRaw, ok := lookup("A3_SIGIL_INSECURE"); ok && strings.TrimSpace(insecureRaw) != "" {
		insecure, err := strconv.ParseBool(strings.TrimSpace(insecureRaw))
		if err != nil {
			return cfg, fmt.Errorf("parse A3_SIGIL_INSECURE: %w", err)
		}
		cfg.Insecure = insecure
		cfg.InsecureSet = true
	}
	if captureRaw, ok := lookup("A3_SIGIL_CAPTURE_PROMPT_INPUT"); ok && strings.TrimSpace(captureRaw) != "" {
		capture, err := strconv.ParseBool(strings.TrimSpace(captureRaw))
		if err != nil {
			return cfg, fmt.Errorf("parse A3_SIGIL_CAPTURE_PROMPT_INPUT: %w", err)
		}
		cfg.CapturePromptInput = capture
	}

	cfg.AuthMode = strings.ToLower(envTrimmed(lookup, "A3_SIGIL_AUTH_MODE"))
	cfg.TenantID = envTrimmed(lookup, "A3_SIGIL_TENANT_ID")
	cfg.BearerToken = envValue(lookup, "A3_SIGIL_BEARER_TOKEN")
	cfg.BasicUser = envTrimmed(lookup, "A3_SIGIL_BASIC_USER")
	cfg.BasicPassword = envValue(lookup, "A3_SIGIL_BASIC_PASSWORD")
	if cfg.AuthMode == "" {
		switch {
		case strings.TrimSpace(cfg.BearerToken) != "":
			cfg.AuthMode = "bearer"
		case strings.TrimSpace(cfg.BasicPassword) != "" || cfg.BasicUser != "":
			cfg.AuthMode = "basic"
		}
	}

	if err := validateSigilRuntimeConfig(cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func validateSigilRuntimeConfig(cfg sigilRuntimeConfig) error {
	switch cfg.AuthMode {
	case "", "none":
		if strings.TrimSpace(cfg.BearerToken) != "" {
			return fmt.Errorf("A3_SIGIL_BEARER_TOKEN requires A3_SIGIL_AUTH_MODE=bearer")
		}
		if strings.TrimSpace(cfg.BasicPassword) != "" || cfg.BasicUser != "" {
			return fmt.Errorf("A3_SIGIL_BASIC_PASSWORD requires A3_SIGIL_AUTH_MODE=basic")
		}
		if cfg.TenantID != "" {
			return fmt.Errorf("A3_SIGIL_TENANT_ID requires A3_SIGIL_AUTH_MODE=basic")
		}
		return nil
	case "bearer":
		if strings.TrimSpace(cfg.BearerToken) == "" {
			return fmt.Errorf("A3_SIGIL_BEARER_TOKEN is required when A3_SIGIL_AUTH_MODE=bearer")
		}
		if cfg.TenantID != "" {
			return fmt.Errorf("A3_SIGIL_TENANT_ID cannot be used when A3_SIGIL_AUTH_MODE=bearer")
		}
		if cfg.BasicUser != "" || strings.TrimSpace(cfg.BasicPassword) != "" {
			return fmt.Errorf("basic auth env vars cannot be used when A3_SIGIL_AUTH_MODE=bearer")
		}
		return nil
	case "basic":
		if strings.TrimSpace(cfg.BasicPassword) == "" {
			return fmt.Errorf("A3_SIGIL_BASIC_PASSWORD is required when A3_SIGIL_AUTH_MODE=basic")
		}
		if cfg.BasicUser == "" && cfg.TenantID == "" {
			return fmt.Errorf("A3_SIGIL_BASIC_USER or A3_SIGIL_TENANT_ID is required when A3_SIGIL_AUTH_MODE=basic")
		}
		if strings.TrimSpace(cfg.BearerToken) != "" {
			return fmt.Errorf("A3_SIGIL_BEARER_TOKEN cannot be used when A3_SIGIL_AUTH_MODE=basic")
		}
		return nil
	default:
		return fmt.Errorf("unsupported A3_SIGIL_AUTH_MODE %q (want bearer, basic, or none)", cfg.AuthMode)
	}
}

func flushSigilOnExit(stderr io.Writer, shutdown sigilShutdownFunc) {
	if shutdown == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sigilShutdownTimeout)
	defer cancel()
	if err := shutdown(ctx); err != nil && stderr != nil {
		fmt.Fprintf(stderr, "warning: flush Sigil telemetry: %v\n", err)
	}
}

func envTrimmed(lookup func(string) (string, bool), key string) string {
	return strings.TrimSpace(envValue(lookup, key))
}

func envValue(lookup func(string) (string, bool), key string) string {
	value, _ := lookup(key)
	return value
}
