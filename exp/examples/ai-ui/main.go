// Command ai-ui demonstrates an A3 HTTP backend used directly by Vercel's
// DefaultChatTransport and @ai-sdk/react in a no-build browser page.
package main

import (
	_ "embed"
	"flag"
	"log"
	"net/http"
	"sync"

	"github.com/grafana/a3"
	aiui "github.com/grafana/a3/pkg/a3/ai-ui"
)

//go:embed index.html
var indexHTML string

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	provider := flag.String("provider", string(a3.Codex), "A3 provider")
	workdir := flag.String("workdir", "", "agent working directory")
	flag.Parse()

	client := a3.New()
	defer func() {
		if err := client.Close(); err != nil {
			log.Printf("clean up A3: %v", err)
		}
	}()

	server := &chatServer{
		provider:      a3.Provider(*provider),
		workdir:       *workdir,
		conversations: make(map[string]a3.ConversationRefs),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", serveIndex)
	mux.Handle("POST /api/chat", aiui.NewHandler(client, server.prepareChat))

	log.Printf("A3 AI SDK UI demo on http://localhost%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

type chatServer struct {
	provider a3.Provider
	workdir  string

	mu            sync.Mutex
	conversations map[string]a3.ConversationRefs
}

func serveIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write([]byte(indexHTML)); err != nil {
		log.Printf("serve index: %v", err)
	}
}

func (s *chatServer) prepareChat(_ *http.Request, message aiui.Message) (aiui.Chat, error) {
	chatID := message.ChatID()
	return aiui.Chat{
		Request: a3.Request{
			Provider:         s.provider,
			Workdir:          s.workdir,
			ConversationRefs: s.conversation(chatID),
		},
		Options: aiui.ChatOptions{
			DisconnectPolicy: aiui.CancelConversation,
			InitialData: []aiui.Data{{
				Name:      "status",
				Value:     "A3 process started",
				Transient: true,
			}},
		},
		Finished: func(result a3.Result, err error) {
			if result.ConversationRefs != "" {
				s.setConversation(chatID, result.ConversationRefs)
			}
			if err != nil {
				log.Printf("chat %q: %v", chatID, err)
			}
		},
	}, nil
}

func (s *chatServer) conversation(id string) a3.ConversationRefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conversations[id]
}

func (s *chatServer) setConversation(id string, conversation a3.ConversationRefs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conversations[id] = conversation
}
