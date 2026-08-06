package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestInteractionModeExchangesOnePromptWithoutEchoingAnswer(t *testing.T) {
	input := strings.NewReader(`{"type":"a3_interaction_response","id":"testecho-question","choiceIds":["continue"],"text":"sensitive"}` + "\n")
	var output bytes.Buffer
	if err := interaction(input, &output, false); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("output lines = %q, want prompt and acknowledgement", lines)
	}
	var prompt map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &prompt); err != nil {
		t.Fatal(err)
	}
	if prompt["type"] != "a3_interaction" || prompt["id"] != "testecho-question" || prompt["kind"] != "selection" {
		t.Fatalf("prompt = %#v", prompt)
	}
	if strings.Contains(output.String(), "sensitive") || !strings.Contains(output.String(), "interaction answered") {
		t.Fatalf("unsafe or missing acknowledgement: %q", output.String())
	}
}

func TestInteractionModeCanEmitSecretPrompt(t *testing.T) {
	input := strings.NewReader(`{"type":"a3_interaction_response","id":"testecho-question","text":"token"}` + "\n")
	var output bytes.Buffer
	if err := interaction(input, &output, true); err != nil {
		t.Fatal(err)
	}

	first, _, _ := strings.Cut(output.String(), "\n")
	var prompt struct {
		AllowText bool `json:"allowText"`
		Secret    bool `json:"secret"`
	}
	if err := json.Unmarshal([]byte(first), &prompt); err != nil {
		t.Fatal(err)
	}
	if !prompt.AllowText || !prompt.Secret {
		t.Fatalf("prompt = %#v, want secret text", prompt)
	}
}
