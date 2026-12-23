package a3

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/cursorsdk"
)

func TestCursorSDKSandboxSelectionReachesSDK(t *testing.T) {
	node, dir, record := fakeSDKDir(t)
	tests := []struct {
		name    string
		options cursorsdk.Options
		want    any
	}{
		{name: "omitted"},
		{name: "named default", options: cursorsdk.Options{Sandbox: cursorsdk.SandboxDefault}},
		{name: "enabled", options: cursorsdk.Options{Sandbox: cursorsdk.SandboxEnabled}, want: true},
		{name: "disabled", options: cursorsdk.Options{Sandbox: cursorsdk.SandboxDisabled}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := New()
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			options := test.options
			options.SDKDir = dir
			_, err := client.Ask(t.Context(), Request{Provider: CursorSDK, CommandPath: node, Prompt: "Hello", CursorSDK: options})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var sent struct {
				CreateOptions struct {
					Local map[string]any `json:"local"`
				} `json:"createOptions"`
			}
			if err := json.Unmarshal(data, &sent); err != nil {
				t.Fatal(err)
			}
			sandbox, present := sent.CreateOptions.Local["sandboxOptions"]
			if test.want == nil {
				if present {
					t.Errorf("default sent sandbox override: %v", sandbox)
				}
			} else if !present || sandbox.(map[string]any)["enabled"] != test.want {
				t.Errorf("sandboxOptions=%v, want enabled=%v", sandbox, test.want)
			}
		})
	}
}

func TestCursorSDKSecurityControlsNeedExplicitSandbox(t *testing.T) {
	node, dir, _ := fakeSDKDir(t)
	for _, mode := range []cursorsdk.Options{{LocalNetwork: true}, {AutoReview: true}, {Sandbox: cursorsdk.SandboxDisabled, LocalNetwork: true}, {Sandbox: cursorsdk.SandboxDisabled, AutoReview: true}} {
		mode.SDKDir = dir
		client := New()
		t.Cleanup(func() {
			if err := client.Close(); err != nil {
				t.Error(err)
			}
		})
		_, err := client.Ask(t.Context(), Request{Provider: CursorSDK, CommandPath: node, Prompt: "Hello", CursorSDK: mode})
		if err == nil || !strings.Contains(err.Error(), "explicitly enabled sandbox") {
			t.Errorf("options=%+v error=%v, want explicit sandbox error", mode, err)
		}
	}
}

func TestCursorSDKRejectsUnknownSandboxSelection(t *testing.T) {
	client := New()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err := client.Start(t.Context(), Request{Provider: CursorSDK, CommandPath: "/must-not-launch", CursorSDK: cursorsdk.Options{Sandbox: cursorsdk.Sandbox("unknown")}})
	if err == nil || !strings.Contains(err.Error(), "unsupported cursor-sdk sandbox") {
		t.Errorf("error=%v, want invalid sandbox rejection", err)
	}
}
