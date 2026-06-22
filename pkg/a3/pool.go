package a3

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// PoolMaxQueueSize is the hard limit on queued jobs waiting for a worker.
const PoolMaxQueueSize = 1000

var (
	// ErrPoolClosed is returned when work is enqueued after a Pool has been closed.
	ErrPoolClosed = errors.New("a3: pool closed")
	// ErrPoolQueueFull is returned when the Pool queue has reached its configured limit.
	ErrPoolQueueFull = errors.New("a3: pool queue full")
)

// Pool queues independent requests and runs them through a Client using the
// Client's max concurrency as the active-agent limit.
type Pool struct {
	client *Client

	mu           sync.Mutex
	cond         *sync.Cond
	queue        []*PoolJob
	closed       bool
	nextID       int64
	maxQueueSize int

	wg sync.WaitGroup
}

type poolConfig struct {
	maxQueueSize int
}

// PoolOption configures a Pool.
type PoolOption func(*poolConfig)

// WithPoolMaxQueueSize sets the maximum number of jobs that may be waiting in
// the pool queue. The value must be between 1 and PoolMaxQueueSize.
func WithPoolMaxQueueSize(n int) PoolOption {
	return func(cfg *poolConfig) {
		cfg.maxQueueSize = n
	}
}

// NewPool starts a request pool using the client's configured max concurrency.
// Configure the limit with WithMaxConcurrent when building the client.
func NewPool(client *Client, opts ...PoolOption) (*Pool, error) {
	if client == nil {
		return nil, errors.New("a3: pool client is nil")
	}
	if client.maxConcurrent <= 0 {
		return nil, errors.New("a3: pool requires a client with finite max concurrency")
	}
	cfg := poolConfig{maxQueueSize: PoolMaxQueueSize}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.maxQueueSize <= 0 {
		return nil, errors.New("a3: pool max queue size must be greater than zero")
	}
	if cfg.maxQueueSize > PoolMaxQueueSize {
		return nil, fmt.Errorf("a3: pool max queue size must be <= %d", PoolMaxQueueSize)
	}
	p := &Pool{client: client, maxQueueSize: cfg.maxQueueSize}
	p.cond = sync.NewCond(&p.mu)
	for i := 0; i < client.maxConcurrent; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p, nil
}

// Enqueue adds a request to the pool and returns a job that can be waited on.
// It returns ErrPoolQueueFull when the waiting queue has reached its configured
// limit.
func (p *Pool) Enqueue(ctx context.Context, req Request) (*PoolJob, error) {
	return p.enqueue(ctx, independentPoolRequest(req))
}

func (p *Pool) enqueue(ctx context.Context, req Request) (*PoolJob, error) {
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
	if len(p.queue) >= p.maxQueueSize {
		return nil, ErrPoolQueueFull
	}
	p.nextID++
	job := &PoolJob{
		id:      p.nextID,
		request: req,
		ctx:     ctx,
		done:    make(chan struct{}),
	}
	p.queue = append(p.queue, job)
	p.cond.Signal()
	return job, nil
}

// EnqueuePrompt copies base, sets its prompt, and enqueues it. It returns
// ErrPoolQueueFull when the waiting queue has reached its configured limit.
func (p *Pool) EnqueuePrompt(ctx context.Context, base Request, prompt string) (*PoolJob, error) {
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
		job := p.next()
		if job == nil {
			return
		}
		job.run(p.client)
	}
}

func (p *Pool) next() *PoolJob {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.queue) == 0 && !p.closed {
		p.cond.Wait()
	}
	if len(p.queue) == 0 {
		return nil
	}
	job := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	return job
}

// PoolJob is one queued pool request.
type PoolJob struct {
	id      int64
	request Request
	ctx     context.Context
	done    chan struct{}

	result Result
	err    error
}

// ID returns the pool-assigned job identifier.
func (j *PoolJob) ID() int64 {
	return j.id
}

// Request returns the request snapshot submitted for this job.
func (j *PoolJob) Request() Request {
	return independentPoolRequest(j.request)
}

// Done is closed when the job finishes.
func (j *PoolJob) Done() <-chan struct{} {
	return j.done
}

// Wait blocks until the job has finished or ctx is cancelled.
func (j *PoolJob) Wait(ctx context.Context) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-j.done:
		return j.result, j.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

func (j *PoolJob) run(client *Client) {
	select {
	case <-j.ctx.Done():
		j.finish(Result{}, j.ctx.Err())
		return
	default:
	}
	result, err := client.Ask(j.ctx, j.request)
	j.finish(result, err)
}

func (j *PoolJob) finish(result Result, err error) {
	j.result = result
	j.err = err
	close(j.done)
}

// independentPoolRequest snapshots a request for a pool job. Pool jobs must
// never share provider context, so the conversation ID is intentionally cleared.
func independentPoolRequest(req Request) Request {
	req.Conversation = ""
	req.ExtraArgs = append([]string(nil), req.ExtraArgs...)
	req.Env = append([]string(nil), req.Env...)
	return req
}
