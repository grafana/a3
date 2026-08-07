// Test overview:
//
// System under test: end-to-end a3 conversation to Vercel UIMessage streaming.
// These tests cover text lifecycle frames, data, safe errors, explicit aborts,
// disconnect policies, and settled backend results.

package aiui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestServeChatStreamsA3ConversationAsUIMessage(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	response := httptest.NewRecorder()
	result, err := ServeChat(context.Background(), response, client, a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: testEchoBinary(t),
		ExtraArgs:   []string{"slow"},
	}, ChatOptions{
		MessageID:   "assistant-1",
		TextPartID:  "text-1",
		InitialData: []Data{{Name: "queue", Value: "running", Transient: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "slow-1\nslow-2\nslow-3\n" {
		t.Fatalf("result.Message = %q", result.Message)
	}

	wantFrames := []string{
		`{"type":"start","messageId":"assistant-1"}`,
		`{"type":"data-queue","data":"running","transient":true}`,
		`{"type":"start-step"}`,
		`data-conversation:running`,
		`{"type":"text-start","id":"text-1"}`,
		`{"type":"text-delta","id":"text-1","delta":"slow-1\n"}`,
		`{"type":"text-delta","id":"text-1","delta":"slow-2\n"}`,
		`{"type":"text-delta","id":"text-1","delta":"slow-3\n"}`,
		`data-conversation:completed`,
		`{"type":"text-end","id":"text-1"}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	got, conversations := normalizeConversationFrames(t, sseData(response.Body.String()))
	if !equalStrings(got, wantFrames) {
		t.Fatalf("frames = %#v, want %#v", got, wantFrames)
	}
	assertSuccessfulConversationFrames(t, conversations, result)
}

func TestServeChatReturnsDetailedErrorAndStreamsSafeError(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	response := httptest.NewRecorder()
	result, err := ServeChat(context.Background(), response, client, a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: testEchoBinary(t),
		ExtraArgs:   []string{"error"},
	}, ChatOptions{MessageID: "assistant-1", TextPartID: "text-1", PublicError: "Agent unavailable"})
	if err == nil {
		t.Fatal("ServeChat error = nil")
	}
	if result.ExitCode != 7 || result.Stderr != "testecho error\n" {
		t.Fatalf("result = %#v", result)
	}
	frames := sseData(response.Body.String())
	_, conversations := normalizeConversationFrames(t, frames)
	if len(conversations) != 2 || conversations[1].Data.State != a3.ConversationStateFailed || conversations[1].Data.ExitCode != 7 {
		t.Fatalf("conversation frames = %#v, want running, failed with exit 7", conversations)
	}
	if !containsString(frames, `{"type":"error","errorText":"Agent unavailable"}`) {
		t.Fatalf("frames do not contain safe error: %#v", frames)
	}
	if strings.Contains(response.Body.String(), "testecho error") {
		t.Fatalf("response leaked backend error: %s", response.Body.String())
	}
	if !containsString(frames, `{"type":"finish","finishReason":"error"}`) {
		t.Fatalf("frames do not contain error finish: %#v", frames)
	}
}

func TestServeChatStreamsSafeStartError(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	ids := make(map[string]struct{})
	for range 2 {
		response := httptest.NewRecorder()
		_, err := ServeChat(context.Background(), response, client, a3.Request{
			Provider: a3.Provider("missing"),
		}, ChatOptions{})
		if !errors.Is(err, a3.ErrUnknownProvider) {
			t.Fatalf("err = %v, want ErrUnknownProvider", err)
		}
		frames := sseData(response.Body.String())
		_, conversations := normalizeConversationFrames(t, frames)
		if len(conversations) != 0 {
			t.Fatalf("start rejection emitted conversation frames: %#v", conversations)
		}
		if len(frames) != 6 {
			t.Fatalf("frames = %#v, want six", frames)
		}
		var start struct {
			Type      string `json:"type"`
			MessageID string `json:"messageId"`
		}
		if err := json.Unmarshal([]byte(frames[0]), &start); err != nil {
			t.Fatal(err)
		}
		if start.Type != "start" || start.MessageID == "" {
			t.Fatalf("start frame = %#v", start)
		}
		if _, duplicate := ids[start.MessageID]; duplicate {
			t.Fatalf("duplicate generated message ID %q", start.MessageID)
		}
		ids[start.MessageID] = struct{}{}
		wantTail := []string{
			`{"type":"start-step"}`,
			`{"type":"finish-step"}`,
			`{"type":"error","errorText":"The agent could not complete the request."}`,
			`{"type":"finish","finishReason":"error"}`,
			`[DONE]`,
		}
		if !equalStrings(frames[1:], wantTail) {
			t.Fatalf("frame tail = %#v, want %#v", frames[1:], wantTail)
		}
	}
}

func TestServeChatRepresentsCancellationSeparatelyFromFailure(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	response := newCancelingResponse(cancel, 4)
	result, err := ServeChat(ctx, response, client, a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: testEchoBinary(t),
		ExtraArgs:   []string{"hang"},
	}, ChatOptions{MessageID: "assistant-1", TextPartID: "text-1", DisconnectPolicy: CancelConversation})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if result.FinishedAt.IsZero() {
		t.Fatal("cancelled result was not settled")
	}
	frames := sseData(response.Body.String())
	if !containsString(frames, `{"type":"abort","reason":"request cancelled"}`) {
		t.Fatalf("frames do not contain abort: %#v", frames)
	}
	for _, frame := range frames {
		if strings.Contains(frame, `"type":"error"`) {
			t.Fatalf("cancel stream contained error chunk: %#v", frames)
		}
	}
}

func TestContinueConversationCapturesResultAfterBrowserCancellation(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	response := newCancelingResponse(cancel, 4)
	result, err := ServeChat(ctx, response, client, a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: testEchoBinary(t),
		ExtraArgs:   []string{"slow"},
	}, ChatOptions{DisconnectPolicy: ContinueConversation})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if result.Message != "slow-1\nslow-2\nslow-3\n" {
		t.Fatalf("result.Message = %q", result.Message)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"abort","reason":"request cancelled"}`) {
		t.Fatalf("response does not contain abort: %s", response.Body.String())
	}
}

func TestContinueConversationCancelsInteractionsAfterBrowserCancellation(t *testing.T) {
	client := a3.New()
	defer func() { _ = client.Close() }()
	commandPath := testEchoBinary(t)
	ctx, cancel := context.WithCancel(context.Background())
	response := newCancelingResponse(cancel, 4)
	type outcome struct {
		result a3.Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := ServeChat(ctx, response, client, a3.Request{
			Provider:    a3.TestEcho,
			CommandPath: commandPath,
			ExtraArgs:   []string{"interaction"},
		}, ChatOptions{DisconnectPolicy: ContinueConversation})
		done <- outcome{result: result, err: err}
	}()

	select {
	case got := <-done:
		if !errors.Is(got.err, ErrAborted) {
			t.Fatalf("err = %v, want ErrAborted", got.err)
		}
		if got.result.Message != "interaction cancelled\n" {
			t.Fatalf("result.Message = %q, want interaction cancellation", got.result.Message)
		}
	case <-time.After(2 * time.Second):
		_ = client.Close()
		t.Fatal("ServeChat remained blocked after its interaction subscriber disconnected")
	}
}

func TestChatOptionsValidateBeforeStartingAConversation(t *testing.T) {
	t.Parallel()

	tests := []ChatOptions{
		{InitialData: []Data{{Name: "not valid"}}},
		{InitialData: []Data{{Name: "activity"}}},
		{InitialData: []Data{{Name: "conversation"}}},
		{MessageMetadata: func() {}},
		{FinishMetadata: func() {}},
		{InitialData: []Data{{Name: "status", Value: func() {}}}},
		{DisconnectPolicy: DisconnectPolicy(99)},
	}
	for _, options := range tests {
		if err := validateOptions(options); err == nil {
			t.Fatalf("validateOptions(%#v) succeeded", options)
		}
	}
}

type cancelingResponse struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	after  int
	mu     sync.Mutex
	flush  int
}

func newCancelingResponse(cancel context.CancelFunc, after int) *cancelingResponse {
	return &cancelingResponse{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, after: after}
}

func (w *cancelingResponse) Flush() {
	w.ResponseRecorder.Flush()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flush++
	if w.flush == w.after {
		w.cancel()
	}
}

func testEchoBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "a3-testecho")
	cmd := exec.Command("go", "build", "-o", path, "../../cmd/a3-testecho")
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build testecho: %v\n%s", err, out)
	}
	return path
}

func sseData(body string) []string {
	var frames []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") {
			frames = append(frames, strings.TrimPrefix(line, "data: "))
		}
	}
	return frames
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type projectedConversationFrame struct {
	ID   string           `json:"id"`
	Data conversationData `json:"data"`
}

func normalizeConversationFrames(t *testing.T, frames []string) ([]string, []projectedConversationFrame) {
	t.Helper()

	normalized := append([]string(nil), frames...)
	var conversations []projectedConversationFrame
	for i, frame := range frames {
		if !strings.HasPrefix(frame, `{"type":"data-conversation"`) {
			continue
		}
		var conversation projectedConversationFrame
		if err := json.Unmarshal([]byte(frame), &conversation); err != nil {
			t.Fatalf("decode conversation frame %d: %v", i, err)
		}
		conversations = append(conversations, conversation)
		normalized[i] = "data-conversation:" + string(conversation.Data.State)
	}
	return normalized, conversations
}

func assertSuccessfulConversationFrames(t *testing.T, frames []projectedConversationFrame, result a3.Result) {
	t.Helper()

	if len(frames) != 2 {
		t.Fatalf("conversation frames = %#v, want running, completed", frames)
	}
	wantStates := []a3.ConversationState{a3.ConversationStateRunning, a3.ConversationStateCompleted}
	wantCapabilities := conversationCapabilitiesData{FollowUp: true, Interactions: true, PermissionInteractions: true}
	for i, frame := range frames {
		if frame.ID != result.ID || frame.Data.Provider != a3.TestEcho || frame.Data.State != wantStates[i] || frame.Data.Capabilities != wantCapabilities || frame.Data.Time.IsZero() {
			t.Fatalf("conversation frame %d = %#v", i, frame)
		}
	}
	running, completed := frames[0].Data, frames[1].Data
	if running.PID <= 0 || running.PGID <= 0 || running.ExitCode != -1 {
		t.Fatalf("running conversation data = %#v", running)
	}
	if completed.PID != running.PID || completed.PGID != running.PGID || completed.ExitCode != result.ExitCode {
		t.Fatalf("completed conversation data = %#v, running = %#v", completed, running)
	}
	if completed.Time.Before(running.Time) {
		t.Fatalf("conversation times = running %v, completed %v", running.Time, completed.Time)
	}
}
