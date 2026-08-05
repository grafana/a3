// Test overview:
//
// System under test: ConversationRefs encoding and provider-specific conversation state updates.
// These tests exercise raw URL base64 round trips, preserving unknown providers, and invalid input handling.
// The suite protects conversation continuity data from corruption across provider integrations.

package a3

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestConversationIDDoesNotExposeCharacterOnlyValidityCheck(t *testing.T) {
	t.Parallel()
	if _, ok := reflect.TypeOf(ConversationRefs("")).MethodByName("IsRawURLEncoded"); ok {
		t.Fatal("ConversationRefs exposes IsRawURLEncoded; use Values for validation")
	}
}

func TestConversationIDRoundTripRawURLBase64(t *testing.T) {
	t.Parallel()
	id := EncodeConversationRefs(map[string]string{
		"claude":   "abc",
		"codex":    "def",
		"opencode": "ghi",
	})
	if strings.ContainsAny(id.String(), "=+/") {
		t.Fatalf("conversation id is not raw URL base64: %q", id)
	}
	values, err := id.Values()
	if err != nil {
		t.Fatal(err)
	}
	if values["claude"] != "abc" || values["codex"] != "def" || values["opencode"] != "ghi" {
		t.Fatalf("unexpected values: %#v", values)
	}
}

func TestConversationIDUpdatePreservesUnknownProviders(t *testing.T) {
	t.Parallel()
	id := EncodeConversationRefs(map[string]string{"claude": "abc", "future": "zzz"})
	next, err := id.WithProvider(Codex, "def")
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
	_, err := ConversationRefs("%not-base64").Values()
	if !errors.Is(err, ErrInvalidConversationRefs) {
		t.Fatalf("got %v, want ErrInvalidConversationRefs", err)
	}
}
