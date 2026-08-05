// Test overview:
//
// System under test: the opaque provider-native Continuation value.
// These tests protect direct native identifier use and keep the removed
// multi-provider bundle API from returning to the public surface.

package a3

import (
	"reflect"
	"testing"
)

func TestContinuationHoldsProviderNativeIDDirectly(t *testing.T) {
	t.Parallel()

	id := Continuation("thread/abc+123==")
	if id.String() != "thread/abc+123==" {
		t.Fatalf("String() = %q, want native ID", id.String())
	}
}

func TestContinuationDoesNotExposeMultiProviderBundleMethods(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeOf(Continuation(""))
	for _, method := range []string{"Get", "Values", "WithProvider"} {
		if _, ok := typ.MethodByName(method); ok {
			t.Fatalf("Continuation exposes removed %s method", method)
		}
	}
}
