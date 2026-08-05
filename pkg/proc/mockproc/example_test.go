// Test overview:
//
// System under test: the public mockproc testing helper API as shown through its package example.
// These tests exercise executable stubbing, PATH prepending, expected arguments, and captured command output.
// The suite protects the documented usage pattern for tests that need fake external commands.

package mockproc_test

import (
	"fmt"
	"os/exec"

	"github.com/grafana/a3/pkg/proc/mockproc"
)

func Example() {
	mockGH, cleanup := mockproc.New("gh")
	defer cleanup()

	mockGH.On(
		mockproc.Args("issue", "list"),
		mockproc.Flags("--state", "all"),
	).Reply("Response")

	out, err := exec.Command(mockGH.Command, "issue", "list", "--state", "all").Output()
	if err != nil {
		panic(err)
	}

	fmt.Print(string(out))

	// Output: Response
}
