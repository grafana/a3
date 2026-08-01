package a3

import (
	"context"
	"errors"
	"sync"
)

// PoolMaxQueueSize is the hard limit on queued processes waiting for a worker.
const PoolMaxQueueSize = 1000

var (
	// ErrPoolClosed is returned when work is enqueued after a Pool has been closed.
	ErrPoolClosed = errors.New("a3: pool closed")
	// ErrPoolQueueFull is returned when the Pool queue has reached its configured limit.
	ErrPoolQueueFull = errors.New("a3: pool queue full")
)

// Pool queues independent requests and runs them through a Client.
//
// Workers are started once in NewPool and match the client's max concurrency.
// Each process clears conversation state before it runs, so pooled prompts do not
// accidentally resume or overwrite one another's sessions.
type Pool struct {
	client *Client

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []*PoolProcess
	closed bool
	nextID int64

	wg sync.WaitGroup
}

// NewPool starts a request pool using the client's configured max concurrency.
//
// Configure the limit with WithMaxConcurrent when building the client. Clients
// with unlimited concurrency are rejected because the pool queue needs a finite
// worker count.
func NewPool(client *Client) (*Pool, error) {
	if client == nil {
		return nil, errors.New("a3: pool client is nil")
	}
	if client.maxConcurrent <= 0 {
		return nil, errors.New("a3: pool requires a client with finite max concurrency")
	}
	p := &Pool{client: client}
	p.cond = sync.NewCond(&p.mu)
	for i := 0; i < client.maxConcurrent; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p, nil
}

// Enqueue adds a request to the pool and returns a process that can be waited on.
// It returns ErrPoolQueueFull when the waiting queue has reached its configured
// limit.
func (p *Pool) Enqueue(ctx context.Context, req Request) (*PoolProcess, error) {
	return p.enqueue(ctx, independentPoolRequest(req))
}

func (p *Pool) enqueue(ctx context.Context, req Request) (*PoolProcess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if len(p.queue) >= PoolMaxQueueSize {
		return nil, ErrPoolQueueFull
	}
	p.nextID++
	process := &PoolProcess{
		id:      newPoolProcessID(p.nextID),
		request: req,
		ctx:     ctx,
		done:    make(chan struct{}),
	}
	p.queue = append(p.queue, process)
	p.cond.Signal()
	return process, nil
}

// EnqueuePrompt copies base, sets its prompt, and enqueues it. It returns
// ErrPoolQueueFull when the waiting queue has reached its configured limit.
func (p *Pool) EnqueuePrompt(ctx context.Context, base Request, prompt string) (*PoolProcess, error) {
	req := independentPoolRequest(base)
	req.Prompt = prompt
	return p.enqueue(ctx, req)
}

// Close stops accepting new work and waits for accepted work to finish.
func (p *Pool) Close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		p.cond.Broadcast()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Pool) worker() {
	defer p.wg.Done()
	for {
		process := p.next()
		if process == nil {
			return
		}
		process.run(p.client)
	}
}

func (p *Pool) next() *PoolProcess {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.queue) == 0 && !p.closed {
		p.cond.Wait()
	}
	if len(p.queue) == 0 {
		return nil
	}
	process := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	return process
}

// PoolProcess is one queued pool request.
//
// A process may be waiting in the queue, actively running, or finished. Done closes
// exactly once when the process result has been recorded.
type PoolProcess struct {
	id      string
	request Request
	ctx     context.Context
	done    chan struct{}

	result Result
	err    error
}

// ID returns the pool-assigned process identifier.
//
// Pool process IDs look like a3-pool-N, where N is a pool-local decimal sequence.
// They are unique within one Pool, but they are not durable process IDs and are
// not written to state.
func (c *PoolProcess) ID() string {
	return c.id
}

// Request returns the request snapshot submitted for this process.
func (c *PoolProcess) Request() Request {
	return independentPoolRequest(c.request)
}

// Done is closed when the process finishes.
func (c *PoolProcess) Done() <-chan struct{} {
	return c.done
}

// Wait blocks until the process has finished or ctx is canceled.
//
// Canceling ctx stops waiting only. Cancel the context passed to Enqueue to
// cancel queued or running pool work.
func (c *PoolProcess) Wait(ctx context.Context) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-c.done:
		return c.result, c.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

func (c *PoolProcess) run(client *Client) {
	select {
	case <-c.ctx.Done():
		c.finish(Result{}, c.ctx.Err())
		return
	default:
	}
	result, err := client.Ask(c.ctx, c.request)
	c.finish(result, err)
}

func (c *PoolProcess) finish(result Result, err error) {
	c.result = result
	c.err = err
	close(c.done)
}

// independentPoolRequest snapshots a request for a pool process. Pool processes must
// never share provider context, so the conversation ID is intentionally cleared.
func independentPoolRequest(req Request) Request {
	req.Conversation = ""
	req.ExtraArgs = append([]string(nil), req.ExtraArgs...)
	req.Env = append([]string(nil), req.Env...)
	return req
}
