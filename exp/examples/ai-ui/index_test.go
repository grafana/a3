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
		`part.type === "data-activity"`,
		`activity.status`,
		`activity.textOffset`,
		`activity.time`,
		`Array.from(text)`,
		`left.data.textOffset - right.data.textOffset`,
		`codePoints.slice(cursor, offset).join("")`,
		`renderMessageParts(message.parts)`,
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

func TestIndexRendersOneReconciledConversationPart(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		`function renderConversation(part)`,
		`part.type === "data-conversation"`,
		`.find(part => part.type === "data-conversation")`,
		`conversation.state`,
		`conversation.provider`,
		`conversation.pid`,
		`conversation.pgid`,
		`conversation.exitCode`,
	} {
		if !strings.Contains(indexHTML, want) {
			t.Fatalf("index.html does not render conversation lifecycle detail %q", want)
		}
	}
}
