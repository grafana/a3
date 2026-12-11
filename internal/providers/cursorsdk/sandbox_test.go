package cursorsdk

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestSandboxPolicyAllowsLoopback runs worker/sandbox.mjs on policy files as
// the SDK writes them, and checks the policy that the real helper then gets.
func TestSandboxPolicyAllowsLoopback(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir, err := workerDir()
	if err != nil {
		t.Fatal(err)
	}
	loopback := `{"version":1,"default":"deny","allow":["127.0.0.0/8","::1/128","localhost"]}`
	for name, test := range map[string]struct {
		policy, want string
		fails        bool
	}{
		"no network gets loopback only": {
			policy: `{"sandbox":{"type":"workspace_readwrite","cwd":"/w","networkAccess":false,"additionalReadwritePaths":["/x"]},"networkPolicyStrict":true}`,
			want:   `{"sandbox":{"type":"workspace_readwrite","cwd":"/w","networkAccess":true,"additionalReadwritePaths":["/x"]},"networkPolicyStrict":true,"networkPolicy":` + loopback + `}`,
		},
		"a read-only sandbox too": {
			policy: `{"sandbox":{"type":"workspace_readonly","cwd":"/w"}}`,
			want:   `{"sandbox":{"type":"workspace_readonly","cwd":"/w","networkAccess":true},"networkPolicy":` + loopback + `}`,
		},
		"an allow list gets loopback added": {
			policy: `{"sandbox":{"type":"workspace_readwrite","networkAccess":true},"networkPolicy":{"version":1,"default":"deny","allow":["github.com","localhost"],"deny":["evil.test"]}}`,
			want:   `{"sandbox":{"type":"workspace_readwrite","networkAccess":true},"networkPolicy":{"version":1,"default":"deny","allow":["github.com","localhost","127.0.0.0/8","::1/128"],"deny":["evil.test"]}}`,
		},
		"all network stays": {
			policy: `{"sandbox":{"type":"workspace_readwrite","networkAccess":true}}`,
			want:   `{"sandbox":{"type":"workspace_readwrite","networkAccess":true}}`,
		},
		"no sandbox stays": {
			policy: `{"sandbox":{"type":"insecure_none"}}`,
			want:   `{"sandbox":{"type":"insecure_none"}}`,
		},
		"a bad file stays and fails": {policy: `{"sandbox":`, want: `{"sandbox":`, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "sandbox-policy")
			if err := os.WriteFile(file, []byte(test.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.CommandContext(t.Context(), node, filepath.Join(dir, "sandbox.mjs"), file).CombinedOutput()
			if (err != nil) != test.fails {
				t.Fatalf("err = %v, want failure %v\n%s", err, test.fails, out)
			}
			got, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want {
				t.Errorf("policy = %s\nwant %s", got, test.want)
			}
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("mode = %v, want the SDK's 0600", info.Mode().Perm())
			}
		})
	}
}
