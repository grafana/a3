package aiui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/grafana/a3"
)

const maxMessageBytes = 1 << 20

const maxInteractionReplyBytes = 64 << 10

// Chat describes one request prepared for NewHandler. Finished, when set, is
// called after ServeChat returns with its settled result and detailed error.
type Chat struct {
	// Request configures the a3 conversation. NewHandler always replaces Prompt with
	// the decoded user text.
	Request a3.Request
	// Options configures the browser stream.
	Options ChatOptions
	// Finished can persist conversation state or report the detailed error.
	Finished func(a3.Result, error)
}

// Handler serves Vercel chat requests and tracks their live conversations so
// authenticated interaction replies can be routed through InteractionReplies.
type Handler struct {
	client  *a3.Client
	prepare func(*http.Request, Message) (Chat, error)

	mu            sync.Mutex
	conversations map[string]*interactionReplyRegistration
}

type interactionReplyConversation interface {
	InteractionReply(context.Context, string, a3.InteractionResponse) error
}

type interactionReplyRegistration struct {
	conversation interactionReplyConversation
}

// InteractionReplyAuthorizer authenticates and authorizes one reply request.
// The callback must verify that the HTTP caller may control conversationID.
// Returning an error rejects the request without looking up the conversation.
type InteractionReplyAuthorizer func(r *http.Request, conversationID string) error

type interactionReplyRequest struct {
	ConversationID string                 `json:"conversationId"`
	InteractionID  string                 `json:"interactionId"`
	Response       a3.InteractionResponse `json:"response"`
}

// NewHandler returns a Handler for Vercel's DefaultChatTransport.
// The prepare callback supplies application-owned a3 settings and optional
// completion work after the handler has decoded and validated the incoming
// UIMessage. Request bodies are limited to 1 MiB.
func NewHandler(client *a3.Client, prepare func(*http.Request, Message) (Chat, error)) *Handler {
	return &Handler{
		client:        client,
		prepare:       prepare,
		conversations: make(map[string]*interactionReplyRegistration),
	}
}

// ServeHTTP serves one Vercel DefaultChatTransport request.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxMessageBytes)
	message, err := DecodeMessage(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.prepare == nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	chat, err := h.prepare(r, message)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if err := validateOptions(chat.Options); err != nil {
		if chat.Finished != nil {
			chat.Finished(a3.Result{}, err)
		}
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	chat.Request.Prompt = message.UserText()
	result, serveErr := serveChat(r.Context(), w, h.client, chat.Request, chat.Options, h.registerConversation)
	if chat.Finished != nil {
		chat.Finished(result, serveErr)
	}
}

// InteractionReplies returns an authenticated POST endpoint for replying to
// running interactions emitted by conversations owned by this Handler. A nil
// authorizer rejects every request. Applications should also protect the
// endpoint with their normal authentication middleware. The JSON body contains
// conversationId, interactionId, and response. Success returns 204; malformed
// or invalid requests return 400, rejected authorization 403, unknown or
// expired IDs 404, completed interactions 409, transport failures 502, and
// unexpected failures 500. Error bodies never contain response values or
// provider details.
func (h *Handler) InteractionReplies(authorize InteractionReplyAuthorizer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if authorize == nil {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxInteractionReplyBytes)
		reply, err := decodeInteractionReply(r.Body)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		if err := authorize(r, reply.ConversationID); err != nil {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}

		conversation := h.conversation(reply.ConversationID)
		if conversation == nil {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}
		err = conversation.InteractionReply(r.Context(), reply.InteractionID, reply.Response)
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		status := interactionReplyStatus(err)
		http.Error(w, http.StatusText(status), status)
	})
}

func decodeInteractionReply(r io.Reader) (interactionReplyRequest, error) {
	decoder := json.NewDecoder(r)
	var reply interactionReplyRequest
	if err := decoder.Decode(&reply); err != nil {
		return interactionReplyRequest{}, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return interactionReplyRequest{}, errors.New("unexpected trailing JSON")
	}
	if reply.ConversationID == "" || reply.InteractionID == "" {
		return interactionReplyRequest{}, errors.New("missing conversation or interaction ID")
	}
	return reply, nil
}

func interactionReplyStatus(err error) int {
	switch {
	case errors.Is(err, a3.ErrInteractionInvalid):
		return http.StatusBadRequest
	case errors.Is(err, a3.ErrInteractionUnknown):
		return http.StatusNotFound
	case errors.Is(err, a3.ErrInteractionCompleted):
		return http.StatusConflict
	case errors.Is(err, a3.ErrInteractionTransport):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func (h *Handler) registerConversation(conversation *a3.Conversation) func() {
	return h.trackConversation(conversation.ID(), conversation)
}

func (h *Handler) trackConversation(id string, conversation interactionReplyConversation) func() {
	registration := &interactionReplyRegistration{conversation: conversation}
	h.mu.Lock()
	h.conversations[id] = registration
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.conversations[id] == registration {
			delete(h.conversations, id)
		}
	}
}

func (h *Handler) conversation(id string) interactionReplyConversation {
	h.mu.Lock()
	defer h.mu.Unlock()
	registration := h.conversations[id]
	if registration == nil {
		return nil
	}
	return registration.conversation
}
