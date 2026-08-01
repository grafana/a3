// Test overview:
//
// System under test: generated process, pool process, and Pi RPC request IDs.
// These tests exercise the documented public ID formats and stable prefixes.
// The suite protects external callers and persisted state from accidental ID shape changes.

package a3

import (
	"regexp"
	"testing"
)

func TestIDFormats(t *testing.T) {
	t.Parallel()

	processIDPattern := regexp.MustCompile(`^a3-process-\d{8}T\d{6}-[0-9a-f]{12}$`)
	if id := newProcessID(); !processIDPattern.MatchString(id) {
		t.Fatalf("process ID = %q, want a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx", id)
	}

	if id := newPoolProcessID(42); id != "a3-pool-42" {
		t.Fatalf("pool process ID = %q, want a3-pool-42", id)
	}

	if id := newPiRPCRequestID(42); id != "a3-rpc-42" {
		t.Fatalf("Pi RPC request ID = %q, want a3-rpc-42", id)
	}
}
