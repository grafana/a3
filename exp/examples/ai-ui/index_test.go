// Test overview:
//
// System under test: the no-build browser demo's frontend integration.
// These tests ensure it uses Vercel's official React UI and transport without
// introducing a custom SSE parser.

package main

import (
	"strings"
	"testing"
)

func TestIndexUsesOfficialVercelReactClient(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		`from "@ai-sdk/react"`,
		`from "ai"`,
		`useChat`,
		`DefaultChatTransport`,
		`api: "/api/chat"`,
		`sendMessage({ text: input })`,
	} {
		if !strings.Contains(indexHTML, want) {
			t.Fatalf("index.html does not contain %q", want)
		}
	}
	for _, custom := range []string{"EventSource", "getReader()", "data: [DONE]"} {
		if strings.Contains(indexHTML, custom) {
			t.Fatalf("index.html contains custom transport logic %q", custom)
		}
	}
}
