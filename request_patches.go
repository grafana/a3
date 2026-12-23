package a3

import (
	"fmt"
	"path/filepath"

	codexoptions "github.com/grafana/a3/pkg/codex"
)

func validateACPSessionOptions(req Request, native bool) error {
	if req.SessionMode != "" && (!native || !usesACP(req.Provider)) {
		return fmt.Errorf("provider %q does not accept a session mode through its protocol", req.Provider)
	}
	if req.ThoughtLevel != "" && (!native || !usesACP(req.Provider)) {
		return fmt.Errorf("provider %q does not accept a thought level through its protocol", req.Provider)
	}
	if req.OpenCode.RewindAfterMessage != "" && (!native || req.Provider != Opencode) {
		return fmt.Errorf("provider %q does not take an OpenCode rewind", req.Provider)
	}
	if req.FollowSubagents && (!native || (req.Provider != Opencode && req.Provider != Antigravity)) {
		return fmt.Errorf("provider %q does not take a subagent follow", req.Provider)
	}
	if req.SystemPromptAppend != "" && (!native || req.Provider != Antigravity) {
		return fmt.Errorf("provider %q does not accept a system prompt append through its protocol", req.Provider)
	}
	if len(req.AdditionalDirectories) > 0 && (!native || !usesACP(req.Provider)) {
		return fmt.Errorf("provider %q does not accept additional directories through its protocol", req.Provider)
	}
	for _, dir := range req.AdditionalDirectories {
		if !filepath.IsAbs(dir) {
			return fmt.Errorf("additional directory %q is not an absolute path", dir)
		}
	}
	return nil
}

func validateCodexApprovals(req Request) error {
	if req.Codex.ApprovalPolicy == "" && req.Codex.ApprovalsReviewer == "" {
		return nil
	}
	if req.Provider != Codex {
		return fmt.Errorf("approval settings are only supported by the Codex runtime")
	}
	switch req.Codex.ApprovalPolicy {
	case "", codexoptions.ApprovalUntrusted, codexoptions.ApprovalOnRequest, codexoptions.ApprovalNever:
	default:
		return fmt.Errorf("unsupported codex approval policy %q", req.Codex.ApprovalPolicy)
	}
	switch req.Codex.ApprovalsReviewer {
	case "", codexoptions.ReviewerUser, codexoptions.ReviewerAutoReview:
		return nil
	default:
		return fmt.Errorf("unsupported codex approvals reviewer %q", req.Codex.ApprovalsReviewer)
	}
}
