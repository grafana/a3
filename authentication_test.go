package a3

import (
	"github.com/grafana/a3/pkg/cursorsdk"
	"testing"
)

func TestSignInReturnsCredentialThroughNeutralAPI(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	client := New()
	defer client.Close()
	key, err := client.SignIn(t.Context(), Request{Provider: CursorSDK, CommandPath: node, CursorSDK: cursorsdk.Options{SDKDir: sdkDir}}, AuthenticationOptions{CredentialName: "a3 test"})
	if err != nil {
		t.Fatal(err)
	}
	if key.Secret == "" || key.Account == "" {
		t.Fatalf("missing credential fields")
	}
}
