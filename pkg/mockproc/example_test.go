package mockproc_test

import (
	"fmt"
	"os/exec"

	"github.com/grafana/a3/pkg/mockproc"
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
