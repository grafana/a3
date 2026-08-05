package aiui

import (
	"net/http"

	"github.com/grafana/a3"
)

const maxMessageBytes = 1 << 20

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

// NewHandler returns an HTTP handler for Vercel's DefaultChatTransport.
// Prepare supplies application-owned a3 settings and optional completion work
// after the handler has decoded and validated the incoming UIMessage. Request
// bodies are limited to 1 MiB.
func NewHandler(client *a3.Client, prepare func(*http.Request, Message) (Chat, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if message.isInteractionContinuation() {
			http.Error(w, ErrInvalidMessage.Error(), http.StatusBadRequest)
			return
		}
		if prepare == nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		chat, err := prepare(r, message)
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
		if err := validateOneShotRequest(chat.Request); err != nil {
			if chat.Finished != nil {
				chat.Finished(a3.Result{}, err)
			}
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		chat.Request.Prompt = message.UserText()
		result, serveErr := ServeChat(r.Context(), w, client, chat.Request, chat.Options)
		if chat.Finished != nil {
			chat.Finished(result, serveErr)
		}
	})
}
