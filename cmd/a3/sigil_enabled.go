//go:build a3sigil

package main

import (
	"fmt"

	"github.com/grafana/a3/pkg/a3"
	"github.com/grafana/a3/pkg/a3sigil"
	"github.com/grafana/sigil/sdks/go/sigil"
)

func newSigilRunHandler(cfg sigilRuntimeConfig) (a3.RunHandler, sigilShutdownFunc, error) {
	if !cfg.Enabled {
		return nil, nil, nil
	}

	sigilCfg := sigil.DefaultConfig()
	if cfg.Endpoint != "" {
		sigilCfg.GenerationExport.Endpoint = cfg.Endpoint
	}
	switch cfg.Protocol {
	case "":
	case "grpc":
		sigilCfg.GenerationExport.Protocol = sigil.GenerationExportProtocolGRPC
	case "http":
		sigilCfg.GenerationExport.Protocol = sigil.GenerationExportProtocolHTTP
	case "none":
		sigilCfg.GenerationExport.Protocol = sigil.GenerationExportProtocolNone
	default:
		return nil, nil, fmt.Errorf("unsupported A3_SIGIL_PROTOCOL %q (want grpc, http, or none)", cfg.Protocol)
	}
	if cfg.InsecureSet {
		sigilCfg.GenerationExport.Insecure = cfg.Insecure
	}
	switch cfg.AuthMode {
	case "", "none":
		sigilCfg.GenerationExport.Auth = sigil.AuthConfig{Mode: sigil.ExportAuthModeNone}
	case "bearer":
		sigilCfg.GenerationExport.Auth = sigil.AuthConfig{
			Mode:        sigil.ExportAuthModeBearer,
			BearerToken: cfg.BearerToken,
		}
	case "basic":
		sigilCfg.GenerationExport.Auth = sigil.AuthConfig{
			Mode:          sigil.ExportAuthModeBasic,
			TenantID:      cfg.TenantID,
			BasicUser:     cfg.BasicUser,
			BasicPassword: cfg.BasicPassword,
		}
	default:
		return nil, nil, fmt.Errorf("unsupported A3_SIGIL_AUTH_MODE %q (want bearer, basic, or none)", cfg.AuthMode)
	}

	client, err := newSigilClient(sigilCfg)
	if err != nil {
		return nil, nil, err
	}
	handler := a3sigil.New(client, a3sigil.Options{
		AgentName:          "a3",
		AgentVersion:       version,
		CapturePromptInput: cfg.CapturePromptInput,
	})
	return handler, handler.Shutdown, nil
}

func newSigilClient(cfg sigil.Config) (client *sigil.Client, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("create Sigil client: %v", recovered)
		}
	}()
	return sigil.NewClient(cfg), nil
}
