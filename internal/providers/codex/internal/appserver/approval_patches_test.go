package codexapp

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestThreadStartCarriesTheApprovalSettings(t *testing.T) {
	tests := []struct {
		name         string
		config       Config
		wantPolicy   string
		wantReviewer any
	}{
		{name: "defaults", wantPolicy: "on-request", wantReviewer: nil},
		{
			name:       "supervised",
			config:     Config{Sandbox: "read-only", ApprovalPolicy: "untrusted", ApprovalsReviewer: "user"},
			wantPolicy: "untrusted", wantReviewer: "user",
		},
		{
			name:       "auto review on resume",
			config:     Config{Conversation: "thread-1", ApprovalPolicy: "on-request", ApprovalsReviewer: "auto_review"},
			wantPolicy: "on-request", wantReviewer: "auto_review",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdin bytes.Buffer
			runtime := New(&stdin, test.config, Callbacks{})
			if err := runtime.Start(); err != nil {
				t.Fatal(err)
			}
			runtime.HandleLine(`{"id":1,"result":{}}`)

			var params map[string]any
			for line := range strings.Lines(stdin.String()) {
				var message struct {
					ID     int            `json:"id"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal([]byte(line), &message) == nil && message.ID == 2 {
					params = message.Params
				}
			}
			if params == nil {
				t.Fatalf("no thread request in %q", stdin.String())
			}
			if params["approvalPolicy"] != test.wantPolicy {
				t.Errorf("approvalPolicy = %v, want %v", params["approvalPolicy"], test.wantPolicy)
			}
			if params["approvalsReviewer"] != test.wantReviewer {
				t.Errorf("approvalsReviewer = %v, want %v", params["approvalsReviewer"], test.wantReviewer)
			}
		})
	}
}
