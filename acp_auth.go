package a3

import (
	"context"
	"fmt"
	"slices"
)

// acpAuthMethod is the method a3 sends with authenticate when an ACP agent
// refuses the session. Only Cursor's cursor_login is sent without the user:
// Cursor refuses every session until it gets authenticate, and cursor_login
// reuses the sign-in that the Cursor CLI stored. Without a usable stored
// sign-in it opens the browser, which describeEnv prevents for a describe.
// Another agent's method can start an interactive sign-in that opens a
// browser, so for it the run fails with the agent's error instead.
func acpAuthMethod(req Request) string {
	if req.signInMethod != "" {
		return req.signInMethod
	}
	if req.Provider == Cursor {
		return "cursor_login"
	}
	return ""
}

// describeEnv keeps a describe of Cursor from opening the browser: nobody
// waits for that sign-in, and callers such as model reads retry it. Cursor's
// cursor_login then fails at once instead.
func describeEnv(req Request) []string {
	if req.Provider != Cursor {
		return req.Env
	}
	return append(slices.Clip(req.Env), "NO_OPEN_BROWSER=1")
}

// signInACP signs an ACP agent in with one of the methods it advertises, such
// as "oauth-personal", and returns when the agent reports the result. The
// agent runs its own sign-in, which can open the user's browser and wait for
// the user. Prompt and Continuation are ignored.
func (c *Client) signInACP(ctx context.Context, req Request, method string) error {
	if !usesACP(req.Provider) {
		return fmt.Errorf("provider %q does not sign in over ACP", req.Provider)
	}
	if method == "" {
		return fmt.Errorf("a sign-in method is required")
	}
	req.Prompt = ""
	req.Continuation = ""
	req.signInMethod = method
	return c.runACPAuth(ctx, req)
}

// signOutACP signs an ACP agent out with its logout request. It fails when
// the agent does not advertise logout. Prompt and Continuation are ignored.
func (c *Client) signOutACP(ctx context.Context, req Request) error {
	if !usesACP(req.Provider) {
		return fmt.Errorf("provider %q does not sign out over ACP", req.Provider)
	}
	req.Prompt = ""
	req.Continuation = ""
	req.signOut = true
	return c.runACPAuth(ctx, req)
}

func (c *Client) runACPAuth(ctx context.Context, req Request) error {
	conversation, err := c.Start(ctx, req)
	if err != nil {
		return err
	}
	for range conversation.Stream(ctx) {
	}
	_, err = conversation.Wait(ctx)
	return err
}
