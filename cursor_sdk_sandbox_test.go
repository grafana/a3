package a3

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/a3/pkg/cursorsdk"
)

// cursorSDKPlatformPackage is the folder of @cursor/sdk's platform package,
// which holds the cursorsandbox helper, in Node's platform and arch names.
func cursorSDKPlatformPackage(sdkDir string) string {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return filepath.Join(sdkDir, "node_modules", "@cursor", "sdk-"+runtime.GOOS+"-"+arch)
}

// sandboxHome is one HOME for the sandbox tests. The worker reads the user's
// sandbox file in HOME, and a3 caches the worker's folder, which is in HOME,
// once per process, so the folder must outlive each test.
var sandboxHome = sync.OnceValue(func() string {
	dir, err := os.MkdirTemp("", "a3-sandbox-home")
	if err != nil {
		panic(err)
	}
	return dir
})

// sandboxTurn runs a "sandbox" turn of the fake SDK with command and returns
// the reply, which is the command's output, and the agent's sandboxOptions.
func sandboxTurn(t *testing.T, node, sdkDir, record string, options cursorsdk.Options, command ...string) (string, map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SANDBOX_COMMAND", string(encoded))
	t.Setenv("HOME", sandboxHome())
	options.SDKDir = sdkDir
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "sandbox", CursorSDK: options,
	})
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
	}
	var sent struct {
		CreateOptions struct {
			Local struct {
				SandboxOptions map[string]any `json:"sandboxOptions"`
			} `json:"local"`
		} `json:"createOptions"`
	}
	content, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &sent); err != nil {
		t.Fatal(err)
	}
	return result.Message, sent.CreateOptions.Local.SandboxOptions
}

// TestCursorSDKLocalNetworkRunsTheHelperWithLoopback proves that with
// LocalNetwork the SDK gets a helper of the worker's own, which runs the
// platform package's helper with the same arguments and a policy that
// allows loopback only; and that without it the SDK keeps its own helper.
func TestCursorSDKLocalNetworkRunsTheHelperWithLoopback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper script needs a shell")
	}
	node, sdkDir, record := fakeSDKDir(t)
	bin := filepath.Join(cursorSDKPlatformPackage(sdkDir), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// The fake helper prints the policy it got, then the rest of its argv.
	fakeHelper := "#!/bin/sh\ncat \"$2\"\necho\nshift 2\necho \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "cursorsandbox"), []byte(fakeHelper), 0o700); err != nil {
		t.Fatal(err)
	}

	reply, sandboxOptions := sandboxTurn(t, node, sdkDir, record, cursorsdk.Options{Sandbox: cursorsdk.SandboxEnabled, LocalNetwork: true}, "/bin/echo", "it's")
	helper, _ := sandboxOptions["binaryPath"].(string)
	if sandboxOptions["enabled"] != true || !filepath.IsAbs(helper) || strings.HasPrefix(helper, sdkDir) {
		t.Fatalf("sandboxOptions = %v, want the worker's own helper", sandboxOptions)
	}
	policyLine, args, _ := strings.Cut(reply, "\n")
	if strings.TrimSpace(args) != "-- /bin/echo it's" {
		t.Errorf("the real helper got %q, want the SDK's arguments", args)
	}
	var policy struct {
		Sandbox       map[string]any `json:"sandbox"`
		NetworkPolicy map[string]any `json:"networkPolicy"`
	}
	if err := json.Unmarshal([]byte(policyLine), &policy); err != nil {
		t.Fatalf("policy %q: %v", policyLine, err)
	}
	allow, _ := json.Marshal(policy.NetworkPolicy["allow"])
	if policy.Sandbox["networkAccess"] != true || policy.Sandbox["type"] != "workspace_readwrite" ||
		policy.NetworkPolicy["default"] != "deny" || string(allow) != `["127.0.0.0/8","::1/128","localhost"]` {
		t.Errorf("policy = %s, want the sandbox with loopback only", policyLine)
	}

	// Without binaryPath, the fake SDK runs the helper it is told, as the SDK
	// runs the one it finds.
	t.Setenv("FAKE_SANDBOX_HELPER", filepath.Join(bin, "cursorsandbox"))
	for name, options := range map[string]cursorsdk.Options{
		"sandbox only": {Sandbox: cursorsdk.SandboxEnabled},
		"no sandbox":   {Sandbox: cursorsdk.SandboxDisabled},
	} {
		t.Run(name, func(t *testing.T) {
			reply, sandboxOptions := sandboxTurn(t, node, sdkDir, record, options, "/bin/echo", "hi")
			if _, ok := sandboxOptions["binaryPath"]; ok || sandboxOptions["enabled"] != (options.Sandbox == cursorsdk.SandboxEnabled) {
				t.Errorf("sandboxOptions = %v, want the SDK's own helper", sandboxOptions)
			}
			if !strings.Contains(reply, `"networkAccess":false`) {
				t.Errorf("reply = %q, want the policy unchanged", reply)
			}
		})
	}
}

// TestCursorSDKLocalNetworkWithoutAHelperKeepsTheSDKs proves that a missing
// platform helper leaves the SDK to find its own, and says so on stderr.
func TestCursorSDKLocalNetworkWithoutAHelperKeepsTheSDKs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper script needs a shell")
	}
	node, sdkDir, record := fakeSDKDir(t)
	t.Setenv("HOME", sandboxHome())
	stderr := localNetworkTurn(t, node, sdkDir, t.TempDir())
	if !strings.Contains(stderr, "no cursorsandbox helper at") {
		t.Errorf("stderr = %q, want a line about the missing helper", stderr)
	}
	assertNoBinaryPath(t, record)
}

// TestCursorSDKLocalNetworkFollowsTheUsersSandboxFile proves that a sandbox
// file of the user or of the workspace keeps the SDK's own helper, so the
// file's network rule holds.
func TestCursorSDKLocalNetworkFollowsTheUsersSandboxFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper script needs a shell")
	}
	for _, where := range []string{"home", "workspace"} {
		t.Run(where, func(t *testing.T) {
			node, sdkDir, record := fakeSDKDir(t)
			bin := filepath.Join(cursorSDKPlatformPackage(sdkDir), "bin")
			if err := os.MkdirAll(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "cursorsandbox"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			home, workdir := sandboxHome(), t.TempDir()
			t.Setenv("HOME", home)
			root := map[string]string{"home": home, "workspace": workdir}[where]
			if err := os.MkdirAll(filepath.Join(root, ".cursor"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(root, ".cursor")) })
			if err := os.WriteFile(filepath.Join(root, ".cursor", "sandbox.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			stderr := localNetworkTurn(t, node, sdkDir, workdir)
			if !strings.Contains(stderr, "sets the sandbox") {
				t.Errorf("stderr = %q, want a line about the sandbox file", stderr)
			}
			assertNoBinaryPath(t, record)
		})
	}
}

// localNetworkTurn runs a LocalNetwork turn of the fake SDK in workdir and
// returns its stderr.
func localNetworkTurn(t *testing.T, node, sdkDir, workdir string) string {
	t.Helper()
	t.Setenv("FAKE_SANDBOX_HELPER", "/bin/echo")
	t.Setenv("FAKE_SANDBOX_COMMAND", `["hi"]`)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: workdir, Prompt: "sandbox",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir, Sandbox: cursorsdk.SandboxEnabled, LocalNetwork: true},
	})
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
	}
	return result.Stderr
}

func assertNoBinaryPath(t *testing.T, record string) {
	t.Helper()
	content, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "binaryPath") {
		t.Errorf("record = %s, want no binaryPath", content)
	}
}

// TestCursorSDKLocalNetworkLetsTheRealSandboxServeLoopback runs the real
// cursorsandbox helper of an installed @cursor/sdk, with the SDK's default
// policy, through the worker: a server on 127.0.0.1 starts and answers,
// while other network and writes outside the workspace stay blocked. Set
// A3_CURSOR_SDK_SANDBOX_DIR to the folder whose node_modules holds the SDK.
func TestCursorSDKLocalNetworkLetsTheRealSandboxServeLoopback(t *testing.T) {
	installed := os.Getenv("A3_CURSOR_SDK_SANDBOX_DIR")
	if installed == "" {
		t.Skip("set A3_CURSOR_SDK_SANDBOX_DIR to an installed @cursor/sdk folder")
	}
	node, sdkDir, record := fakeSDKDir(t)
	platform := cursorSDKPlatformPackage(sdkDir)
	if err := os.Symlink(cursorSDKPlatformPackage(installed), platform); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, ".a3-sandbox-write-test")
	t.Cleanup(func() { _ = os.Remove(outside) })
	// The probe prints one word per check.
	probe := `
const http = require("node:http"), net = require("node:net"), fs = require("node:fs");
const server = http.createServer((req, res) => res.end("ok"));
server.on("error", (e) => { console.log("bind:" + e.code); probeRest(); });
server.listen(0, "127.0.0.1", () => {
  http.get("http://127.0.0.1:" + server.address().port + "/", (res) => {
    console.log("serve:" + res.statusCode); server.close(); probeRest();
  }).on("error", (e) => { console.log("serve:" + e.code); probeRest(); });
});
function probeRest() {
  try { fs.writeFileSync(process.argv[1], "x"); console.log("outside:written"); } catch (e) { console.log("outside:" + e.code); }
  try { fs.writeFileSync("inside.txt", "x"); console.log("inside:written"); } catch (e) { console.log("inside:" + e.code); }
  const socket = net.connect({ host: "1.1.1.1", port: 80, timeout: 3000 });
  socket.on("connect", () => { console.log("external:connected"); socket.destroy(); });
  socket.on("error", (e) => console.log("external:" + e.code));
  socket.on("timeout", () => { console.log("external:timeout"); socket.destroy(); });
}
`
	for name, test := range map[string]struct {
		options cursorsdk.Options
		want    string
	}{
		"default":       {cursorsdk.Options{Sandbox: cursorsdk.SandboxEnabled}, "bind:EPERM outside:EPERM inside:written external:EPERM"},
		"local network": {cursorsdk.Options{Sandbox: cursorsdk.SandboxEnabled, LocalNetwork: true}, "serve:200 outside:EPERM inside:written external:EPERM"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FAKE_SANDBOX_HELPER", filepath.Join(platform, "bin", "cursorsandbox"))
			reply, _ := sandboxTurn(t, node, sdkDir, record, test.options, node, "-e", probe, outside)
			if got := strings.Join(strings.Fields(reply), " "); got != test.want {
				t.Errorf("probe = %q, want %q", got, test.want)
			}
		})
	}
}
