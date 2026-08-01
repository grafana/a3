package a3

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ConversationID stores provider-specific continuation tokens in one portable
// value.
//
// The encoded form is safe to pass through CLI flags, task files, and JSON
// state. Each provider owns only its own entry, so a process can update one
// provider's token without discarding the others.
type ConversationID string

// ErrInvalidConversationID reports malformed encoded conversation state.
var ErrInvalidConversationID = errors.New("invalid conversation id")

// EncodeConversation encodes provider continuation tokens into one ID.
//
// Empty provider names and empty values are omitted. The returned value is
// raw-URL-base64 encoded so it can be passed through flags and JSON safely.
func EncodeConversation(values map[string]string) ConversationID {
	q := url.Values{}
	for k, v := range values {
		if k == "" || v == "" {
			continue
		}
		q.Set(k, v)
	}
	return ConversationID(base64.RawURLEncoding.EncodeToString([]byte(q.Encode())))
}

// ParseConversationID decodes an encoded conversation ID into provider values.
//
// An empty ID returns an empty map. Malformed input returns
// ErrInvalidConversationID wrapped with decode details when available.
func ParseConversationID(id string) (map[string]string, error) {
	if id == "" {
		return map[string]string{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConversationID, err)
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConversationID, err)
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k == "" || len(v) == 0 {
			return nil, ErrInvalidConversationID
		}
		out[k] = v[0]
	}
	return out, nil
}

// Values returns all provider continuation tokens stored in id.
func (id ConversationID) Values() (map[string]string, error) {
	return ParseConversationID(string(id))
}

// Get returns the continuation token for provider, if present.
func (id ConversationID) Get(provider Provider) (string, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	return values[string(provider)], nil
}

// WithProvider returns a copy of id with provider set to value.
//
// Passing an empty value removes the provider token.
func (id ConversationID) WithProvider(provider Provider, value string) (ConversationID, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	if value == "" {
		delete(values, string(provider))
	} else {
		values[string(provider)] = value
	}
	return EncodeConversation(values), nil
}

// String returns the encoded conversation ID.
func (id ConversationID) String() string {
	return string(id)
}

// IsRawURLEncoded reports whether id looks like a raw-URL-base64 value.
func (id ConversationID) IsRawURLEncoded() bool {
	s := string(id)
	return s != "" && !strings.Contains(s, "=") && !strings.ContainsAny(s, "+/")
}
