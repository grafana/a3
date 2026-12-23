package main

import (
	"fmt"
	"testing"
)

func TestCursorSDKSandboxCLISelections(t *testing.T) {
	for _, test := range []struct {
		name  string
		flags []string
		want  string
	}{
		{name: "omitted", want: ""},
		{name: "default", flags: []string{"--cursor-sdk-sandbox", "default"}, want: ""},
		{name: "on", flags: []string{"--cursor-sdk-sandbox", "on"}, want: "enabled"},
		{name: "off equals", flags: []string{"--cursor-sdk-sandbox=off"}, want: "disabled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--provider", "cursor-sdk"}, test.flags...)
			args = append(args, "prompt")
			req, err := parseRequestForTest(args)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(req.CursorSDK.Sandbox); got != test.want {
				t.Errorf("sandbox=%q, want %q", got, test.want)
			}
			if req.Codex.Sandbox != "" {
				t.Errorf("cursor-sdk sandbox polluted Codex options: %v", req.Codex)
			}
			if len(req.ExtraArgs) != 0 {
				t.Errorf("managed sandbox leaked to native arguments: %v", req.ExtraArgs)
			}
		})
	}
}

func TestCursorSDKSandboxCLIRejectsInvalidValues(t *testing.T) {
	for _, args := range [][]string{
		{"--provider", "cursor-sdk", "--cursor-sdk-sandbox=perhaps"},
		{"--provider", "cursor-sdk", "--cursor-sdk-sandbox"},
		{"--provider", "codex", "--cursor-sdk-sandbox=on"},
	} {
		if _, err := parseRequestForTest(args); err == nil {
			t.Errorf("accepted invalid sandbox arguments: %v", args)
		}
	}
}
