package aiui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

// ErrAborted reports that the HTTP request ended before the A3 process did.
var ErrAborted = errors.New("ai-ui: chat aborted")

// DisconnectPolicy controls what happens to A3 when the HTTP request ends.
type DisconnectPolicy int

const (
	// ContinueProcess keeps A3 running to capture a settled result. This is the
	// default and prevents a browser connection from implicitly owning A3.
	ContinueProcess DisconnectPolicy = iota
	// CancelProcess gracefully stops A3, escalating to a kill after a timeout.
	CancelProcess
)

const defaultPublicError = "The agent could not complete the request."

var fallbackMessageSequence atomic.Uint64

// ChatOptions controls the small set of application-owned stream details.
// Empty IDs are derived from the A3 process ID.
type ChatOptions struct {
	// MessageID is the assistant UIMessage ID sent to the browser.
	MessageID string
	// TextPartID is the ID shared by text-start, text-delta, and text-end.
	TextPartID string
	// MessageMetadata is attached to the message start chunk.
	MessageMetadata any
	// InitialData is written after message start and before assistant text.
	InitialData []Data
	// PublicError replaces detailed backend errors in the browser stream.
	PublicError string
	// DisconnectPolicy determines whether a disconnected browser stops A3.
	DisconnectPolicy DisconnectPolicy
}

// ServeChat starts A3 and writes its text response in Vercel's UIMessage stream
// format. It always returns a settled A3 Result after a successful start,
// including when the browser disconnects.
func ServeChat(ctx context.Context, w http.ResponseWriter, client *a3.Client, request a3.Request, options ChatOptions) (a3.Result, error) {
	if err := validateOptions(options); err != nil {
		return a3.Result{}, err
	}
	stream, err := newSSEWriter(w)
	if err != nil {
		return a3.Result{}, err
	}
	if client == nil {
		err := errors.New("ai-ui: nil A3 client")
		return a3.Result{}, errors.Join(err, writeStartError(stream, options))
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Process lifetime is deliberately detached from HTTP cancellation. The
	// selected DisconnectPolicy below is the only place a disconnect stops A3.
	process, err := client.Enqueue(context.WithoutCancel(ctx), request)
	if err != nil {
		return a3.Result{}, errors.Join(err, writeStartError(stream, options))
	}
	return streamProcess(ctx, stream, process, options)
}

func validateOptions(options ChatOptions) error {
	if options.DisconnectPolicy != ContinueProcess && options.DisconnectPolicy != CancelProcess {
		return fmt.Errorf("ai-ui: invalid disconnect policy %d", options.DisconnectPolicy)
	}
	if _, err := json.Marshal(startChunk(options.MessageID, options.MessageMetadata)); err != nil {
		return fmt.Errorf("ai-ui: encode message metadata: %w", err)
	}
	for _, data := range options.InitialData {
		chunk, err := newDataChunk(data)
		if err != nil {
			return err
		}
		if _, err := json.Marshal(chunk); err != nil {
			return fmt.Errorf("ai-ui: encode data %q: %w", data.Name, err)
		}
	}
	return nil
}

func streamProcess(ctx context.Context, writer chunkWriter, process *a3.Process, options ChatOptions) (a3.Result, error) {
	messageID := options.MessageID
	if messageID == "" {
		messageID = process.ID()
	}
	textID := options.TextPartID
	if textID == "" {
		textID = messageID + "-text"
	}
	initial := []chunk{startChunk(messageID, options.MessageMetadata)}
	for _, data := range options.InitialData {
		dataChunk, _ := newDataChunk(data)
		initial = append(initial, dataChunk)
	}
	initial = append(initial,
		chunk{Type: chunkStartStep},
		chunk{Type: chunkTextStart, ID: textID},
	)
	for _, chunk := range initial {
		if err := writer.writeChunk(chunk); err != nil {
			return settleAfterDisconnect(process, options, err)
		}
	}

	streamCtx, stopStream := context.WithCancel(context.Background())
	defer stopStream()
	stream := process.Stream(streamCtx)
	for {
		select {
		case <-ctx.Done():
			stopStream()
			result, waitErr := settleProcess(process, options)
			terminalErr := writeAbort(writer, textID)
			return result, errors.Join(ErrAborted, waitErr, terminalErr)
		default:
		}

		select {
		case <-ctx.Done():
			stopStream()
			result, waitErr := settleProcess(process, options)
			terminalErr := writeAbort(writer, textID)
			return result, errors.Join(ErrAborted, waitErr, terminalErr)
		case raw, ok := <-stream:
			if !ok {
				return finishProcess(writer, process, textID, options)
			}
			event, ok := raw.(a3.TextEvent)
			if !ok {
				continue
			}
			if err := writer.writeChunk(chunk{Type: chunkTextDelta, ID: textID, Delta: event.Delta}); err != nil {
				stopStream()
				return settleAfterDisconnect(process, options, err)
			}
		}
	}
}

func finishProcess(writer chunkWriter, process *a3.Process, textID string, options ChatOptions) (a3.Result, error) {
	result, waitErr := process.Wait(context.Background())
	chunks := []chunk{{Type: chunkTextEnd, ID: textID}, {Type: chunkFinishStep}}
	if waitErr != nil {
		publicError := options.PublicError
		if publicError == "" {
			publicError = defaultPublicError
		}
		chunks = append(chunks,
			chunk{Type: chunkError, ErrorText: publicError},
			finishChunk("error", nil),
		)
	} else {
		chunks = append(chunks, finishChunk("stop", nil))
	}
	var writeErr error
	for _, chunk := range chunks {
		if err := writer.writeChunk(chunk); err != nil {
			writeErr = err
			break
		}
	}
	writeErr = errors.Join(writeErr, writer.close())
	return result, errors.Join(waitErr, writeErr)
}

func writeAbort(writer chunkWriter, textID string) error {
	var err error
	for _, chunk := range []chunk{
		{Type: chunkTextEnd, ID: textID},
		{Type: chunkFinishStep},
		{Type: chunkAbort, Reason: "request cancelled"},
	} {
		if writeErr := writer.writeChunk(chunk); writeErr != nil {
			err = writeErr
			break
		}
	}
	return errors.Join(err, writer.close())
}

func settleAfterDisconnect(process *a3.Process, options ChatOptions, disconnectErr error) (a3.Result, error) {
	result, waitErr := settleProcess(process, options)
	return result, errors.Join(ErrAborted, disconnectErr, waitErr)
}

func settleProcess(process *a3.Process, options ChatOptions) (a3.Result, error) {
	if options.DisconnectPolicy == CancelProcess {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		stopErr := process.Shutdown(stopCtx)
		cancel()
		if errors.Is(stopErr, context.DeadlineExceeded) {
			stopErr = errors.Join(stopErr, process.Kill(context.Background()))
		}
		result, waitErr := process.Wait(context.Background())
		return result, errors.Join(stopErr, waitErr)
	}
	return process.Wait(context.Background())
}

func writeStartError(writer chunkWriter, options ChatOptions) error {
	publicError := options.PublicError
	if publicError == "" {
		publicError = defaultPublicError
	}
	messageID := options.MessageID
	if messageID == "" {
		messageID = newMessageID()
	}
	var writeErr error
	for _, chunk := range []chunk{
		startChunk(messageID, options.MessageMetadata),
		{Type: chunkError, ErrorText: publicError},
		finishChunk("error", nil),
	} {
		if err := writer.writeChunk(chunk); err != nil {
			writeErr = err
			break
		}
	}
	return errors.Join(writeErr, writer.close())
}

func newMessageID() string {
	var random [12]byte
	if _, err := rand.Read(random[:]); err == nil {
		return "a3-message-" + hex.EncodeToString(random[:])
	}
	// Entropy failures are exceptional, but a timestamp plus a process-local
	// sequence still avoids reusing the constant ID that reconciliation cannot
	// tolerate.
	return fmt.Sprintf("a3-message-%d-%d", time.Now().UnixNano(), fallbackMessageSequence.Add(1))
}
