package a3

import (
	"context"
	"errors"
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

// Pool queues independent requests and runs them through a Client.
//
// Workers are started once in NewPool and match the client's max concurrency.
// Each job clears conversation state before it runs, so pooled prompts do not
// accidentally resume or overwrite one another's sessions.
type Pool struct {
	client *Client

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []*PoolJob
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
	if len(p.queue) >= PoolMaxQueueSize {
		return nil, ErrPoolQueueFull
	}
	p.nextID++
	job := &PoolJob{
		id:      newPoolJobID(p.nextID),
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
//
// A job may be waiting in the queue, actively running, or finished. Done closes
// exactly once when the job result has been recorded.
type PoolJob struct {
	id      string
	request Request
	ctx     context.Context
	done    chan struct{}

	result Result
	err    error
}

// ID returns the pool-assigned job identifier.
//
// Pool job IDs are strings like a3-pool-1. They are unique within one Pool, but
// they are not durable run IDs and are not written to state.
func (j *PoolJob) ID() string {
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

// Wait blocks until the job has finished or ctx is canceled.
//
// Canceling ctx stops waiting only. Cancel the context passed to Enqueue to
// cancel queued or running pool work.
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
