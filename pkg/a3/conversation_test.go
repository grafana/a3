// Test overview:
//
// System under test: ConversationID encoding and provider-specific conversation state updates.
// These tests exercise raw URL base64 round trips, preserving unknown providers, and invalid input handling.
// The suite protects conversation continuity data from corruption across provider integrations.

package a3

import (
	"errors"
	"strings"
	"testing"
)

func TestConversationIDRoundTripRawURLBase64(t *testing.T) {
	t.Parallel()
	id := EncodeConversation(map[string]string{
		"claude":   "abc",
		"codex":    "def",
		"opencode": "ghi",
	})
	if strings.ContainsAny(id.String(), "=+/") {
		t.Fatalf("conversation id is not raw URL base64: %q", id)
	}
	values, err := ParseConversationID(id.String())
	if err != nil {
		t.Fatal(err)
	}
	if values["claude"] != "abc" || values["codex"] != "def" || values["opencode"] != "ghi" {
		t.Fatalf("unexpected values: %#v", values)
	}
}

func TestConversationIDUpdatePreservesUnknownProviders(t *testing.T) {
	t.Parallel()
	id := EncodeConversation(map[string]string{"claude": "abc", "future": "zzz"})
	next, err := id.WithProvider(ProviderCodex, "def")
	if err != nil {
		t.Fatal(err)
	}
	values, err := next.Values()
	if err != nil {
		t.Fatal(err)
	}
	if values["claude"] != "abc" || values["codex"] != "def" || values["future"] != "zzz" {
		t.Fatalf("unexpected values: %#v", values)
	}
}

func TestConversationIDInvalidInput(t *testing.T) {
	t.Parallel()
	_, err := ParseConversationID("%not-base64")
	if !errors.Is(err, ErrInvalidConversationID) {
		t.Fatalf("got %v, want ErrInvalidConversationID", err)
	}
}
