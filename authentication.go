package a3

import (
	"context"
	"fmt"
	"time"
)

// AuthenticationOptions select a provider's advertised authentication method.
type AuthenticationOptions struct {
	Method         string
	CredentialName string
	OpenURL        func(string)
}

// Credential is an optional secret returned by an agent's sign-in flow.
// The caller owns its storage and must avoid logging Secret.
type Credential struct {
	Secret    string
	Account   string
	ExpiresAt time.Time
}

// SignIn authenticates the selected provider. It ignores prompt content,
// continuation and turn-only controls, and model, session mode and thought
// level selections, reporting supplied fields through WithWarningHandler.
// Launch, provider and security configuration retain their normal validation.
func (c *Client) SignIn(ctx context.Context, req Request, options AuthenticationOptions) (Credential, error) {
	req = c.operationRequest("SignIn", req)
	if req.Provider == CursorSDK {
		native, err := c.signInCursorSDK(ctx, req, options.CredentialName, options.OpenURL)
		if err != nil {
			return Credential{}, err
		}
		credential := Credential{Secret: native.APIKey, Account: native.Email}
		if native.ExpiresAtMs > 0 {
			credential.ExpiresAt = time.UnixMilli(native.ExpiresAtMs)
		}
		return credential, nil
	}
	if !usesACP(req.Provider) {
		return Credential{}, fmt.Errorf("provider %q does not support sign-in", req.Provider)
	}
	return Credential{}, c.signInACP(ctx, req, options.Method)
}

// SignOut asks the selected provider to end its stored login session. It ignores
// the same request fields as SignIn and reports them through WithWarningHandler.
func (c *Client) SignOut(ctx context.Context, req Request) error {
	req = c.operationRequest("SignOut", req)
	return c.signOutACP(ctx, req)
}
