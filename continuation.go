package a3

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
)

// Continuation stores the opaque, provider-specific state needed to continue a
// prior provider conversation.
//
// A completed [Result] returns its Continuation. Pass that value to a later
// [Request] for the same provider to ask it to resume the previous provider
// session:
//
//	first, err := client.Ask(ctx, a3.Request{
//		Provider: a3.Codex,
//		Prompt:   "Inspect this repository.",
//	})
//	if err != nil {
//		return err
//	}
//	second, err := client.Ask(ctx, a3.Request{
//		Provider:     a3.Codex,
//		Continuation: first.Continuation,
//		Prompt:       "Now summarize the findings.",
//	})
//
// A3 does not create or interpret these tokens: the selected provider creates
// and consumes its own state. The encoded form lets A3 preserve the entries for
// multiple providers in one portable value, safe to persist or pass through
// flags and JSON.
type Continuation string

// ErrInvalidContinuation reports malformed encoded conversation state.
var ErrInvalidContinuation = errors.New("invalid conversation continuation")

// EncodeContinuation encodes provider continuation tokens into one value.
//
// Empty provider names and empty values are omitted. The returned value is
// raw-URL-base64 encoded so it can be passed through flags and JSON safely.
func EncodeContinuation(values map[string]string) Continuation {
	q := url.Values{}
	for k, v := range values {
		if k == "" || v == "" {
			continue
		}
		q.Set(k, v)
	}
	return Continuation(base64.RawURLEncoding.EncodeToString([]byte(q.Encode())))
}

// parseContinuation decodes conversation continuation into provider values.
//
// An empty value returns an empty map. Malformed input returns
// ErrInvalidContinuation wrapped with decode details when available.
func parseContinuation(id string) (map[string]string, error) {
	if id == "" {
		return map[string]string{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContinuation, err)
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContinuation, err)
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k == "" || len(v) == 0 {
			return nil, ErrInvalidContinuation
		}
		out[k] = v[0]
	}
	return out, nil
}

// Values returns all provider continuation tokens stored in id.
func (id Continuation) Values() (map[string]string, error) {
	return parseContinuation(string(id))
}

// Get returns the continuation token for provider, if present.
func (id Continuation) Get(provider Provider) (string, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	return values[string(provider)], nil
}

// WithProvider returns a copy of id with provider set to value.
//
// Passing an empty value removes the provider token.
func (id Continuation) WithProvider(provider Provider, value string) (Continuation, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	if value == "" {
		delete(values, string(provider))
	} else {
		values[string(provider)] = value
	}
	return EncodeContinuation(values), nil
}

// String returns the encoded conversation continuation.
func (id Continuation) String() string {
	return string(id)
}
