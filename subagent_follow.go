package a3

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/grafana/a3/internal/providers"
	providerantigravity "github.com/grafana/a3/internal/providers/antigravity"
	provideropencode "github.com/grafana/a3/internal/providers/opencode"
)

const (
	// openCodeEventsConnectTimeout bounds the wait for the answer of the
	// server's event stream.
	openCodeEventsConnectTimeout = 10 * time.Second
	// maxOpenCodeEventBytes bounds one server event, such as a tool part
	// with its output.
	maxOpenCodeEventBytes = 32 << 20
	// antigravityChildPoll is how often a3 reads the child conversations'
	// files.
	antigravityChildPoll = 500 * time.Millisecond
)

// startSubagentFollow follows the subagents of the ACP session for the rest
// of the run. A follow that fails says so in Result.Stderr and leaves the
// subagents out; the turn goes on.
func (r *Conversation) startSubagentFollow(session string) {
	var err error
	switch r.req.Provider {
	case Opencode:
		err = r.followOpenCodeChildren(session)
	case Antigravity:
		err = r.followAntigravityChildren(session)
	default:
		err = fmt.Errorf("provider %q does not take a subagent follow", r.req.Provider)
	}
	if err != nil {
		r.subagentFollowFailed(err)
	}
}

func (r *Conversation) subagentFollowFailed(err error) {
	r.emit(Event{Type: EventStderr, Time: time.Now(), Data: fmt.Sprintf("a3: follow the %s subagents: %v", r.req.Provider, err)})
}

// followOpenCodeChildren reads the events of OpenCode's server and reports
// the child sessions of session. It connects before it returns, so no event
// of the turn's prompt is missed.
func (r *Conversation) followOpenCodeChildren(session string) error {
	server := r.req.openCodeServer
	if server == nil {
		return errors.New("the OpenCode server is not started")
	}
	events, err := server.subscribe(r.runCtx)
	if err != nil {
		return err
	}
	children := provideropencode.NewChildren(session)
	go func() {
		defer func() { _ = events.Close() }()
		err := readServerSentEvents(events, maxOpenCodeEventBytes, func(data []byte) {
			r.appendChildWork(children.Observe(data))
		})
		// The stream ends with the process, after the run.
		if r.runCtx.Err() != nil || r.wasStopped() || (r.acpRPC != nil && r.acpRPC.Completed()) {
			return
		}
		if err == nil {
			err = errors.New("the server ended its event stream")
		}
		r.subagentFollowFailed(err)
	}()
	return nil
}

// subscribe opens the server's event stream for the run's directory. The
// stream lasts until ctx ends or the server closes it.
func (s *openCodeServer) subscribe(ctx context.Context) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	endpoint := s.url + "/event?" + url.Values{"directory": {s.directory}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	request.SetBasicAuth("opencode", s.password)
	request.Header.Set("Accept", "text/event-stream")
	// Only the wait for the answer is bounded; the stream itself is not.
	timer := time.AfterFunc(openCodeEventsConnectTimeout, cancel)
	response, err := s.client.Do(request)
	if !timer.Stop() && err == nil {
		_ = response.Body.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("OpenCode server GET event: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		cancel()
		return nil, fmt.Errorf("OpenCode server GET event: %s", response.Status)
	}
	return cancelOnClose{ReadCloser: response.Body, cancel: cancel}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close()
}

// readServerSentEvents passes the data of each server-sent event to handle,
// until the stream ends. An event larger than limit fails the read.
func readServerSentEvents(stream io.Reader, limit int, handle func([]byte)) error {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, min(64<<10, limit)), limit)
	var data []byte
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if len(data) > 0 {
				handle(data)
				data = nil
			}
			continue
		}
		value, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		if len(data) > 0 {
			data = append(data, '\n')
		}
		data = append(data, bytes.TrimPrefix(value, []byte(" "))...)
	}
	return scanner.Err()
}

// followAntigravityChildren reads the files of the child conversations that
// session starts and reports them, every antigravityChildPoll.
func (r *Conversation) followAntigravityChildren(session string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dataDir, err := providerantigravity.DataDir(r.spec.Args, r.requestEnv, home)
	if err != nil {
		return err
	}
	children, err := providerantigravity.NewChildren(dataDir, session)
	if err != nil {
		return err
	}
	follow := &antigravityFollow{conversation: r, children: children}
	r.antigravityFollow.Store(follow)
	go func() {
		defer follow.close()
		ticker := time.NewTicker(antigravityChildPoll)
		defer ticker.Stop()
		for {
			select {
			case <-r.runCtx.Done():
				return
			case <-ticker.C:
			}
			if !follow.poll() {
				return
			}
		}
	}()
	return nil
}

// antigravityFollow is the follow of one run's Antigravity children. The
// poll loop and the run's hold after its prompt both read the files.
type antigravityFollow struct {
	conversation *Conversation
	mu           sync.Mutex
	children     *providerantigravity.Children
	failed       bool
}

// poll reads the children's files and reports false once they cannot be
// read.
func (f *antigravityFollow) poll() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed {
		return false
	}
	event, err := f.children.Poll()
	f.conversation.appendChildWork(event)
	if f.conversation.acpRPC != nil && (len(event.Threads) > 0 || len(event.Text) > 0 || len(event.Activities) > 0) {
		f.conversation.acpRPC.NoteProgress()
	}
	if err != nil {
		f.failed = true
		f.conversation.subagentFollowFailed(err)
	}
	return !f.failed
}

// busy reads the files again and reports work that the root still does for
// its children; a follow that failed reports none.
func (f *antigravityFollow) busy() bool {
	if !f.poll() {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.children.Busy()
}

// stopRunning ends the children that still run when the run ends: agy's
// process ends with the run, and the children with it.
func (f *antigravityFollow) stopRunning() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conversation.appendChildWork(providers.StreamEvent{Threads: f.children.StopRunning()})
}

func (f *antigravityFollow) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.children.Close()
}

// antigravityBusy is the run's hold after its prompt, for
// provideracp.Config.HoldAfterPrompt.
func (r *Conversation) antigravityBusy() bool {
	follow := r.antigravityFollow.Load()
	return follow != nil && follow.busy()
}

// requestEnv reads a variable as the provider process gets it: the
// command's additions over a3's own environment.
func (r *Conversation) requestEnv(key string) string {
	for i := len(r.spec.Env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(r.spec.Env[i], key+"="); ok {
			return value
		}
	}
	return os.Getenv(key)
}

// appendChildWork adds the work of child threads that a3 reads outside the
// provider's protocol. Every text fragment and activity names its thread. A
// thread that starts comes before its work, and one that ends after it.
func (r *Conversation) appendChildWork(event providers.StreamEvent) {
	threads := func(running bool) {
		for _, thread := range event.Threads {
			if (thread.Status == string(StatusRunning)) != running {
				continue
			}
			r.appendThreadWithOrigin(ThreadEvent{
				ID: ThreadID(thread.ID), ParentID: ThreadID(thread.ParentID), Status: Status(thread.Status),
				Title: thread.Title, Prompt: thread.Prompt, Progress: thread.Progress,
			}, thread.KnownOnly)
		}
	}
	threads(true)
	for _, fragment := range event.Text {
		r.appendThreadText(fragment.ID, fragment, ThreadID(fragment.ThreadID))
	}
	now := time.Now()
	for _, activity := range event.Activities {
		r.appendActivityAtCurrentText(ActivityEvent{
			ID: activity.ID, ThreadID: ThreadID(activity.ThreadID), Kind: ActivityKind(activity.Kind), Status: Status(activity.Status),
			Label: activity.Label, Detail: activity.Detail, Tool: activity.Tool, Time: now,
		})
	}
	threads(false)
}

// acpHoldAfterPrompt keeps an Antigravity run open while its children work,
// for a request that follows them. agy 1.5 runs a child apart from the
// prompt, and the child ends with agy's process.
func acpHoldAfterPrompt(r *Conversation) func() bool {
	if !r.req.FollowSubagents || r.req.Provider != Antigravity {
		return nil
	}
	return r.antigravityBusy
}

// antigravityPromptInactivityTimeout bounds how long an open Antigravity ACP
// prompt may go completely silent before the turn is stopped.
const antigravityPromptInactivityTimeout = 15 * time.Minute

func acpPromptInactivityTimeout(provider Provider) time.Duration {
	if provider == Antigravity {
		return antigravityPromptInactivityTimeout
	}
	return 0
}
