// Test overview:
//
// System under test: the mockproc helper for creating deterministic fake command-line programs in tests.
// These tests exercise matched invocations, stderr and exit status handling, incomplete stubs, PATH discovery, flag forms, and unexpected calls.
// The suite protects test doubles for external tools from accepting the wrong command shape.

package mockproc

import (
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestCommandRepliesToMatchedInvocation(t *testing.T) {
	t.Parallel()

	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("issue", "list"), Flags("--state", "all")).Reply("Response")

	out, err := exec.Command(mockGH.Command, "issue", "list", "--state", "all").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "Response" {
		t.Fatalf("stdout = %q, want Response", out)
	}

	calls, err := mockGH.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("len(calls) = %d, want 1", len(calls))
	}
	if !reflect.DeepEqual(calls[0].Args, []string{"issue", "list", "--state", "all"}) {
		t.Fatalf("call args = %#v", calls[0].Args)
	}
}

func TestCommandExitsWithStatusAndStderr(t *testing.T) {
	t.Parallel()

	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("auth", "status")).Exit(3, "something wrong")

	out, err := exec.Command(mockGH.Command, "auth", "status").CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %T, want *exec.ExitError", err)
	}
	if exitErr.ExitCode() != 3 {
		t.Fatalf("exit code = %d, want 3", exitErr.ExitCode())
	}
	if string(out) != "something wrong" {
		t.Fatalf("combined output = %q", out)
	}
}

func TestIncompleteStubDoesNotMatch(t *testing.T) {
	t.Parallel()

	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("issue", "list"))

	out, err := exec.Command(mockGH.Command, "issue", "list").CombinedOutput()
	if err == nil {
		t.Fatal("expected incomplete stub to fail")
	}
	if !strings.Contains(string(out), "mockproc: unexpected args: issue list") {
		t.Fatalf("combined output = %q", out)
	}
}

func TestPrependPathMakesNamedCommandDiscoverable(t *testing.T) {
	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("repo", "view")).Reply("repo details")
	mockGH.PrependPath(t)

	out, err := exec.Command("gh", "repo", "view").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "repo details" {
		t.Fatalf("stdout = %q, want repo details", out)
	}
}

func TestFlagsMatchEqualsForm(t *testing.T) {
	t.Parallel()

	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("issue", "list"), Flags("--state", "all")).Reply("issues")

	out, err := exec.Command(mockGH.Command, "issue", "list", "--state=all").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "issues" {
		t.Fatalf("stdout = %q, want issues", out)
	}
}

func TestUnexpectedInvocationFails(t *testing.T) {
	t.Parallel()

	mockGH, cleanup := New("gh")
	defer cleanup()

	mockGH.On(Args("issue", "list")).Reply("issues")

	out, err := exec.Command(mockGH.Command, "repo", "list").CombinedOutput()
	if err == nil {
		t.Fatal("expected unmatched command to fail")
	}
	if !strings.Contains(string(out), "mockproc: unexpected args: repo list") {
		t.Fatalf("combined output = %q", out)
	}
}
