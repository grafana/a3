package a3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// openCodeRewindTimeout bounds the server requests of one rewind.
const openCodeRewindTimeout = 30 * time.Second

// openCodeServer is the HTTP server that `opencode acp` starts for its own
// ACP agent. ACP cannot fork a session at a message, so a rewind forks it
// there, and ACP does not report the work of child sessions, so a3 reads it
// from the server's events. The server listens on loopback and asks for a
// password made for this run.
type openCodeServer struct {
	url      string
	password string
	// directory selects the project instance, as OpenCode's clients do.
	directory string
	// after is OpenCode.RewindAfterMessage, empty for a run that does not
	// rewind.
	after  string
	client *http.Client
}

// attachOpenCodeServer starts OpenCode's server on a free loopback port with
// a new password, for a request that rewinds its session or follows its
// subagents.
func attachOpenCodeServer(req *Request, spec *CommandSpec) error {
	rewind := req.OpenCode.RewindAfterMessage != ""
	follow := req.FollowSubagents && req.Provider == Opencode
	if !rewind && !follow {
		return nil
	}
	if req.Provider != Opencode {
		return fmt.Errorf("provider %q does not take an OpenCode rewind", req.Provider)
	}
	if rewind && req.Continuation == "" {
		return errors.New("an OpenCode rewind needs a session to resume")
	}
	port, err := freeLoopbackPort()
	if err != nil {
		return fmt.Errorf("find a port for the OpenCode server: %w", err)
	}
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("make the OpenCode server password: %w", err)
	}
	password := base64.RawURLEncoding.EncodeToString(secret)
	spec.Args = append(spec.Args, "--hostname", "127.0.0.1", "--port", strconv.Itoa(port))
	spec.Env = append(spec.Env, "OPENCODE_SERVER_USERNAME=opencode", "OPENCODE_SERVER_PASSWORD="+password)
	req.openCodeServer = &openCodeServer{
		url:       "http://127.0.0.1:" + strconv.Itoa(port),
		password:  password,
		directory: spec.Workdir,
		after:     req.OpenCode.RewindAfterMessage,
		client:    &http.Client{},
	}
	return nil
}

// freeLoopbackPort returns a port that was free on 127.0.0.1. OpenCode takes
// only a port number, so another process could take it first; the run then
// fails to start and the caller starts a new session.
func freeLoopbackPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return port, listener.Close()
}

type openCodeMessage struct {
	Info struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	} `json:"info"`
}

// rewind forks session before the first user message after s.after and
// returns the fork. A session with no user message after it is already
// there.
func (s *openCodeServer) rewind(ctx context.Context, session string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, openCodeRewindTimeout)
	defer cancel()
	var messages []openCodeMessage
	if err := s.call(ctx, http.MethodGet, session, "message", nil, &messages); err != nil {
		return "", err
	}
	after := -1
	for i, message := range messages {
		if message.Info.ID == s.after {
			after = i
			break
		}
	}
	if after < 0 {
		return "", fmt.Errorf("the session has no message %s to rewind to", s.after)
	}
	boundary := -1
	for i := after + 1; i < len(messages); i++ {
		if messages[i].Info.Role == "user" {
			boundary = i
			break
		}
	}
	if boundary < 0 {
		return session, nil
	}
	var fork struct {
		ID string `json:"id"`
	}
	if err := s.call(ctx, http.MethodPost, session, "fork", map[string]string{"messageID": messages[boundary].Info.ID}, &fork); err != nil {
		return "", err
	}
	if fork.ID == "" {
		return "", errors.New("OpenCode returned a fork without an ID")
	}
	var kept []openCodeMessage
	if err := s.call(ctx, http.MethodGet, fork.ID, "message", nil, &kept); err != nil {
		return "", err
	}
	if len(kept) != boundary {
		return "", fmt.Errorf("the fork kept %d messages, want %d", len(kept), boundary)
	}
	return fork.ID, nil
}

// call sends one request about session to the server and decodes the answer
// into out.
func (s *openCodeServer) call(ctx context.Context, method, session, action string, body, out any) error {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	endpoint := s.url + "/session/" + url.PathEscape(session) + "/" + action + "?" + url.Values{"directory": {s.directory}}.Encode()
	request, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return err
	}
	request.SetBasicAuth("opencode", s.password)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("OpenCode server %s %s: %w", method, action, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("read the OpenCode server answer to %s: %w", action, err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("OpenCode server %s %s: %s", method, action, response.Status)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode the OpenCode server answer to %s: %w", action, err)
	}
	return nil
}

// openCodeRewindSession returns the ACP hook that rewinds the session through
// server, or nil without a rewind.
func openCodeRewindSession(server *openCodeServer) func(context.Context, string) (string, error) {
	if server == nil || server.after == "" {
		return nil
	}
	return server.rewind
}
