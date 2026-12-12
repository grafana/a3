// Test overview:
//
// System under test: provider executable discovery for supported production coding-agent integrations.
// These tests exercise stable provider ordering, environment executable overrides, unavailable provider reporting, and context cancellation.
// The suite protects public discovery behavior from accidentally exposing test-only providers or failing when optional CLIs are absent.

package a3

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestDiscoverProvidersReportsProductionProvidersInStableOrder(t *testing.T) {
	binDir := t.TempDir()
	claudeBin := writeExecutable(t, binDir, "claude")
	geminiBin := writeExecutable(t, binDir, "gemini")
	piBin := writeExecutable(t, binDir, "pi")
	gcxBin := writeExecutable(t, binDir, "gcx")
	codexBin := writeExecutable(t, t.TempDir(), "codex-custom")
	missingQwenBin := filepath.Join(t.TempDir(), executableName("qwen-custom"))

	t.Setenv("PATH", binDir)
	t.Setenv("A3_CLAUDE_BIN", "")
	t.Setenv("A3_CODEX_BIN", codexBin)
	t.Setenv("A3_GEMINI_BIN", "")
	t.Setenv("A3_QWEN_BIN", missingQwenBin)
	t.Setenv("A3_OPENCODE_BIN", "")
	t.Setenv("A3_PI_BIN", "")
	t.Setenv("A3_GCX_BIN", "")

	got, err := DiscoverProviders(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	gotProviders := make([]Provider, 0, len(got))
	for _, info := range got {
		gotProviders = append(gotProviders, info.Provider)
	}
	wantProviders := []Provider{
		Claude,
		Codex,
		Gemini,
		Cursor,
		Qwen,
		Opencode,
		Pi,
		GrafanaAssistant,
		CursorSDK, Antigravity,
	}
	if !reflect.DeepEqual(gotProviders, wantProviders) {
		t.Fatalf("providers = %#v, want %#v", gotProviders, wantProviders)
	}

	assertProviderInfo(t, got[0], ProviderInfo{
		Provider:  Claude,
		Command:   "claude",
		Path:      claudeBin,
		Available: true,
	})
	assertProviderInfo(t, got[1], ProviderInfo{
		Provider:  Codex,
		Command:   codexBin,
		Path:      codexBin,
		Available: true,
	})
	assertProviderInfo(t, got[2], ProviderInfo{
		Provider:  Gemini,
		Command:   "gemini",
		Path:      geminiBin,
		Available: true,
	})
	assertProviderInfo(t, got[3], ProviderInfo{Provider: Cursor, Command: "cursor-agent", Available: false})
	assertProviderInfo(t, got[4], ProviderInfo{
		Provider:  Qwen,
		Command:   missingQwenBin,
		Available: false,
	})
	assertProviderInfo(t, got[5], ProviderInfo{
		Provider:  Opencode,
		Command:   "opencode",
		Available: false,
	})
	assertProviderInfo(t, got[6], ProviderInfo{
		Provider:  Pi,
		Command:   "pi",
		Path:      piBin,
		Available: true,
	})
	assertProviderInfo(t, got[7], ProviderInfo{
		Provider:  GrafanaAssistant,
		Command:   "gcx",
		Path:      gcxBin,
		Available: true,
	})
}

func TestDiscoverProvidersReturnsUnavailableProvidersWithoutFailing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, key := range []string{
		"A3_CLAUDE_BIN",
		"A3_CODEX_BIN",
		"A3_GEMINI_BIN",
		"A3_CURSOR_BIN",
		"A3_QWEN_BIN",
		"A3_OPENCODE_BIN",
		"A3_PI_BIN",
		"A3_GCX_BIN",
	} {
		t.Setenv(key, "")
	}

	got, err := DiscoverProviders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("len(got) = %d, want 10", len(got))
	}
	for _, info := range got {
		if info.Available {
			t.Fatalf("%s Available = true, want false", info.Provider)
		}
		if info.Path != "" {
			t.Fatalf("%s Path = %q, want empty path", info.Provider, info.Path)
		}
		if info.Command == "" {
			t.Fatalf("%s Command is empty", info.Provider)
		}
	}
}

func TestDiscoverProvidersHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, err := DiscoverProviders(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got != nil {
		t.Fatalf("got = %#v, want nil results", got)
	}
}

func assertProviderInfo(t *testing.T, got, want ProviderInfo) {
	t.Helper()
	if got != want {
		t.Fatalf("ProviderInfo = %#v, want %#v", got, want)
	}
}

func writeExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, executableName(name))
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func executableName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
