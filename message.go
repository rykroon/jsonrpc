package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
)

// DefaultMaxBatchSize is the batch size limit of NewServer and NewMessageHandler.
const DefaultMaxBatchSize = 100

// BatchMode selects how HandleMessage processes the elements of a batch.
type BatchMode int

const (
	// BatchSequential serves one element at a time, in order. The default.
	BatchSequential BatchMode = iota
	// BatchConcurrent serves every request in its own goroutine, all at once;
	// SetMaxBatchSize bounds how many.
	BatchConcurrent
)

func (m BatchMode) String() string {
	switch m {
	case BatchSequential:
		return "BatchSequential"
	case BatchConcurrent:
		return "BatchConcurrent"
	}
	return fmt.Sprintf("BatchMode(%d)", int(m))
}

// MessageHandler handles one encoded JSON-RPC message, a request or a batch,
// and returns the reply's bytes, or nil if there is nothing to send. It is the
// server-side mirror of Sender: transports such as jsonrpchttp.Handler hand
// each message they receive to one. *Server implements it, and
// NewMessageHandler makes one from any RequestHandler; wrap one to add
// message-level behaviour such as logging raw traffic.
type MessageHandler interface {
	HandleMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// MessageHandlerFunc adapts a plain function into a MessageHandler, mirroring
// SenderFunc.
type MessageHandlerFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f MessageHandlerFunc) HandleMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

// messageHandler is the default MessageHandler. It owns decoding, validation,
// and batches, and passes next only valid requests.
type messageHandler struct {
	next RequestHandler
	// maxBatch caps the elements in one batch; 0 means no limit.
	maxBatch int
	// batchMode selects sequential or concurrent batch processing.
	batchMode BatchMode
}

// NewMessageHandler returns a MessageHandler that passes each valid request to
// h, for serving a MethodDispatcher or other RequestHandler without a Server.
// It behaves as Server.HandleMessage does with the default batch settings. An
// error from h is answered as DefaultErrorHandler would; wrap h with
// ErrorHandlerMiddleware to decide otherwise.
func NewMessageHandler(h RequestHandler) MessageHandler {
	return &messageHandler{next: h, maxBatch: DefaultMaxBatchSize}
}

// HandleMessage implements MessageHandler; see Server.HandleMessage.
func (mh *messageHandler) HandleMessage(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	if data.Kind() != '[' {
		resp := mh.decodeAndHandle(ctx, data)
		if resp.IsZero() {
			return nil, nil
		}
		return marshalResponse(resp)
	}
	elems, err := mh.splitBatch(data)
	if err != nil {
		// A batch-level failure has no request to blame and no id to echo.
		return marshalResponse(NewErrorResponse(messageError(err), ID{}))
	}
	responses := mh.handleBatch(ctx, elems)
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// decodeAndHandle decodes one encoded request, a whole message or one batch
// element, and handles it. An invalid request is answered without next. The
// zero Response means no reply.
func (mh *messageHandler) decodeAndHandle(ctx context.Context, data jsontext.Value) Response {
	var req Request
	// Default options: a server's never apply to the envelope.
	err := json.Unmarshal(data, &req)
	if err == nil {
		err = checkRequest(req)
	}
	if err != nil {
		// Answered even without an id, as only a valid request can be a
		// notification. An id read before the failure lets the client correlate.
		return NewErrorResponse(messageError(err), req.ID())
	}

	resp, err := mh.next.HandleRequest(ctx, req)
	if req.IsNotification() {
		return Response{}
	}
	if err == nil {
		err = checkResponse(req, resp)
	}
	if err != nil {
		return NewErrorResponse(DefaultErrorHandler(ctx, req, err), req.ID())
	}
	// Middleware may have changed the id.
	resp.id = req.ID()
	return resp
}

// checkRequest reports a decoded request that is not a valid one.
func checkRequest(req Request) error {
	if req.JSONRPC() != Version {
		return invalidRequest(`jsonrpc must be "2.0"`)
	}
	if req.Method() == "" {
		return invalidRequest("missing method")
	}
	return nil
}

// checkResponse reports a response that could not be marshaled, which only
// middleware or a hand-written RequestHandler can produce.
func checkResponse(req Request, resp Response) error {
	if resp.IsZero() {
		return fmt.Errorf("jsonrpc: method %q returned no response", req.Method())
	}
	if len(resp.result) > 0 && !resp.result.IsValid() {
		return fmt.Errorf("jsonrpc: method %q returned a result that is not valid JSON", req.Method())
	}
	return nil
}

// messageError gives the Error for a message that is not a valid request: Invalid
// Request for an *InvalidRequestError, otherwise a Parse error.
func messageError(err error) Error {
	if ire, ok := errors.AsType[*InvalidRequestError](err); ok {
		return NewError(CodeInvalidRequest, ire.Err.Error())
	}
	// Drop json/v2's *SemanticError framing; the client wants the cause.
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.Err != nil {
		err = se.Err
	}
	return NewError(CodeParseError, err.Error())
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// splitBatch splits a batch into its elements. A whole-batch failure
// (malformed, empty, over the limit) is an error for messageError. Duplicate
// names are allowed here so they fail per element.
func (mh *messageHandler) splitBatch(data jsontext.Value) ([]jsontext.Value, error) {
	var elems []jsontext.Value
	if err := json.Unmarshal(data, &elems, jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, err
	}
	if len(elems) == 0 {
		return nil, invalidRequest("empty batch")
	}
	if limit := mh.maxBatch; limit > 0 && len(elems) > limit {
		return nil, invalidRequest(fmt.Sprintf("batch of %d exceeds limit of %d", len(elems), limit))
	}
	return elems, nil
}

// handleBatch handles each element under the BatchMode and returns the
// non-zero responses in batch order.
func (mh *messageHandler) handleBatch(ctx context.Context, elems []jsontext.Value) []Response {
	results := make([]Response, len(elems))
	if mh.batchMode == BatchConcurrent && len(elems) > 1 {
		mh.handleConcurrent(ctx, elems, results)
	} else {
		for i, elem := range elems {
			results[i] = mh.decodeAndHandle(ctx, elem)
		}
	}

	responses := results[:0]
	for _, resp := range results {
		if !resp.IsZero() {
			responses = append(responses, resp)
		}
	}
	return responses
}

// handleConcurrent handles each element in its own goroutine. The first panic
// value is re-raised after all finish, so it reaches the caller instead of
// crashing the process.
func (mh *messageHandler) handleConcurrent(ctx context.Context, elems []jsontext.Value, results []Response) {
	var (
		wg       sync.WaitGroup
		panicMu  sync.Mutex
		panicked any
	)
	for i, elem := range elems {
		wg.Go(func() {
			defer func() {
				if v := recover(); v != nil {
					panicMu.Lock()
					if panicked == nil {
						panicked = v
					}
					panicMu.Unlock()
				}
			}()
			results[i] = mh.decodeAndHandle(ctx, elem)
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
}
