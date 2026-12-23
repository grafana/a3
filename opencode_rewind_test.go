package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/opencode"
)

// fakeOpenCodeServer serves the session messages and forks of OpenCode's
// server, behind its basic auth.
type fakeOpenCodeServer struct {
	t        *testing.T
	password string
	sessions map[string][]string // session ID → "<id>:<role>" messages
	forkedAt string
}

func (f *fakeOpenCodeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, password, ok := r.BasicAuth()
	if !ok || user != "opencode" || password != f.password {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if got := r.URL.Query().Get("directory"); got != "/work" {
		f.t.Errorf("directory = %q", got)
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 3 || parts[0] != "session" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	messages, found := f.sessions[parts[1]]
	if !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch {
	case r.Method == http.MethodGet && parts[2] == "message":
		out := make([]map[string]any, 0, len(messages))
		for _, message := range messages {
			id, role, _ := strings.Cut(message, ":")
			out = append(out, map[string]any{"info": map[string]string{"id": id, "role": role}, "parts": []any{}})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && parts[2] == "fork":
		var body struct {
			MessageID string `json:"messageID"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.forkedAt = body.MessageID
		index := slices.IndexFunc(messages, func(message string) bool { return strings.HasPrefix(message, body.MessageID+":") })
		f.sessions["ses_fork"] = append([]string(nil), messages[:index]...)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "ses_fork"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestOpenCodeRewindForksBeforeTheNextUserMessage(t *testing.T) {
	tests := []struct {
		name     string
		after    string
		want     string
		forkedAt string
		err      string
	}{
		// The first turn's last step ran a tool only, so its last text is
		// not its last message.
		{name: "fork", after: "msg_2", want: "ses_fork", forkedAt: "msg_4"},
		{name: "nothing after", after: "msg_5", want: "ses_old"},
		{name: "unknown message", after: "msg_9", err: "no message msg_9"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeOpenCodeServer{t: t, password: "secret", sessions: map[string][]string{
				"ses_old": {"msg_1:user", "msg_2:assistant", "msg_3:assistant", "msg_4:user", "msg_5:assistant"},
			}}
			server := httptest.NewServer(fake)
			t.Cleanup(server.Close)
			rewind := &openCodeServer{url: server.URL, password: "secret", directory: "/work", after: test.after, client: server.Client()}

			got, err := rewind.rewind(t.Context(), "ses_old")
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), test.err) {
					t.Fatalf("rewind = %q, %v; want an error with %q", got, err, test.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want || fake.forkedAt != test.forkedAt {
				t.Fatalf("rewind = %q forked at %q; want %q forked at %q", got, fake.forkedAt, test.want, test.forkedAt)
			}
		})
	}
}

func TestOpenCodeRewindNeedsThePassword(t *testing.T) {
	fake := &fakeOpenCodeServer{t: t, password: "secret", sessions: map[string][]string{"ses_old": {"msg_1:user"}}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	rewind := &openCodeServer{url: server.URL, password: "wrong", directory: "/work", after: "msg_1", client: server.Client()}
	if _, err := rewind.rewind(t.Context(), "ses_old"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("rewind with a wrong password = %v, want a 401 error", err)
	}
}

func TestAttachOpenCodeServerStartsAPrivateServer(t *testing.T) {
	req := Request{Provider: Opencode, Continuation: "ses_old", OpenCode: opencode.Options{RewindAfterMessage: "msg_2"}}
	spec := CommandSpec{Args: []string{"acp"}, Workdir: "/work"}
	if err := attachOpenCodeServer(&req, &spec); err != nil {
		t.Fatal(err)
	}
	server := req.openCodeServer
	if server == nil || server.after != "msg_2" || server.directory != "/work" || len(server.password) < 32 {
		t.Fatalf("server = %+v", server)
	}
	if len(spec.Args) != 5 || spec.Args[1] != "--hostname" || spec.Args[2] != "127.0.0.1" || spec.Args[3] != "--port" ||
		server.url != "http://127.0.0.1:"+spec.Args[4] {
		t.Fatalf("args = %v, url %q", spec.Args, server.url)
	}
	if !slices.Contains(spec.Env, "OPENCODE_SERVER_PASSWORD="+server.password) || !slices.Contains(spec.Env, "OPENCODE_SERVER_USERNAME=opencode") {
		t.Fatal("the server password is not in the environment")
	}

	plain := Request{Provider: Opencode}
	plainSpec := CommandSpec{Args: []string{"acp"}}
	if err := attachOpenCodeServer(&plain, &plainSpec); err != nil || plain.openCodeServer != nil || len(plainSpec.Args) != 1 {
		t.Fatalf("a turn without a rewind got a server: %v %+v %v", err, plain.openCodeServer, plainSpec.Args)
	}
	follow := Request{Provider: Opencode, FollowSubagents: true}
	followSpec := CommandSpec{Args: []string{"acp"}, Workdir: "/work"}
	if err := attachOpenCodeServer(&follow, &followSpec); err != nil || follow.openCodeServer == nil || len(followSpec.Args) != 5 {
		t.Fatalf("a new session that follows its subagents got no server: %v %+v %v", err, follow.openCodeServer, followSpec.Args)
	}
	if openCodeRewindSession(follow.openCodeServer) != nil {
		t.Fatal("a turn without a rewind got the rewind hook")
	}
	agy := Request{Provider: Antigravity, FollowSubagents: true}
	if err := attachOpenCodeServer(&agy, &CommandSpec{}); err != nil || agy.openCodeServer != nil {
		t.Fatalf("Antigravity got an OpenCode server: %v %+v", err, agy.openCodeServer)
	}
	for name, bad := range map[string]Request{
		"no session": {Provider: Opencode, OpenCode: opencode.Options{RewindAfterMessage: "msg_2"}},
		"other CLI":  {Provider: Cursor, Continuation: "s", OpenCode: opencode.Options{RewindAfterMessage: "msg_2"}},
	} {
		if err := attachOpenCodeServer(&bad, &CommandSpec{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
