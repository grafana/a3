package a3

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type ConversationID string

var ErrInvalidConversationID = errors.New("invalid conversation id")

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

func (id ConversationID) Values() (map[string]string, error) {
	return ParseConversationID(string(id))
}

func (id ConversationID) Get(provider Provider) (string, error) {
	values, err := id.Values()
	if err != nil {
		return "", err
	}
	return values[string(provider)], nil
}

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

func (id ConversationID) String() string {
	return string(id)
}

func (id ConversationID) IsRawURLEncoded() bool {
	s := string(id)
	return s != "" && !strings.Contains(s, "=") && !strings.ContainsAny(s, "+/")
}
