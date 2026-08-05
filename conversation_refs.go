package a3

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
)

// ConversationRefs stores provider-specific continuation tokens in one portable
// value.
//
// The encoded form is safe to pass through CLI flags, task files, and JSON
// state. Each provider owns only its own entry, so a conversation can update one
// provider's token without discarding the others.
type ConversationRefs string

// ErrInvalidConversationRefs reports malformed encoded conversation state.
var ErrInvalidConversationRefs = errors.New("invalid conversation refs")

// EncodeConversationRefs encodes provider continuation tokens into one value.
//
// Empty provider names and empty values are omitted. The returned value is
// raw-URL-base64 encoded so it can be passed through flags and JSON safely.
func EncodeConversationRefs(values map[string]string) ConversationRefs {
	q := url.Values{}
	for k, v := range values {
		if k == "" || v == "" {
			continue
		}
		q.Set(k, v)
	}
	return ConversationRefs(base64.RawURLEncoding.EncodeToString([]byte(q.Encode())))
}

// parseConversationRefs decodes conversation refs into provider values.
//
// An empty value returns an empty map. Malformed input returns
// ErrInvalidConversationRefs wrapped with decode details when available.
func parseConversationRefs(id string) (map[string]string, error) {
	if id == "" {
		return map[string]string{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConversationRefs, err)
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConversationRefs, err)
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k == "" || len(v) == 0 {
			return nil, ErrInvalidConversationRefs
		}
		out[k] = v[0]
	}
	return out, nil
}

// Values returns all provider continuation tokens stored in id.
func (id ConversationRefs) Values() (map[string]string, error) {
	return parseConversationRefs(string(id))
}

// Get returns the continuation token for provider, if present.
func (id ConversationRefs) Get(provider Provider) (string, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	return values[string(provider)], nil
}

// WithProvider returns a copy of id with provider set to value.
//
// Passing an empty value removes the provider token.
func (id ConversationRefs) WithProvider(provider Provider, value string) (ConversationRefs, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	if value == "" {
		delete(values, string(provider))
	} else {
		values[string(provider)] = value
	}
	return EncodeConversationRefs(values), nil
}

// String returns the encoded conversation refs.
func (id ConversationRefs) String() string {
	return string(id)
}
