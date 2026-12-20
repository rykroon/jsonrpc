package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
)

// Handler is a typed method: decoded params P in, result R or an error out.
type Handler[P, R any] func(context.Context, P) (R, error)

// RawHandler takes the request, its params still undecoded, and returns result
// bytes or an error. The request has passed the server's checks: the version is
// "2.0" and the method is registered. Dispatch and the response id come from
// the request Serve received, so a Request a middleware passes to next changes
// only what the handlers after it see. A nil result is sent as null; a result
// that is not valid JSON is an error. Every error goes to the ErrorHandler.
// A RawHandler must be safe for concurrent use: overlapping ServeMessage calls,
// and the elements of a batch under BatchConcurrent, run it at once.
type RawHandler func(ctx context.Context, req Request) (jsontext.Value, error)

// Middleware wraps a RawHandler. mw[0] is outermost. The RawHandler it returns
// must be safe for concurrent use.
type Middleware func(next RawHandler) RawHandler

// ErrorHandler turns every error the server reports, from decoding, a handler,
// or Serve itself, into the Error sent back. err may carry an Error (see
// FromError). req
// is zero when nothing could be decoded and may be partial after a failed
// decode. It also runs for notifications, whose result is discarded, so the
// failure can be logged. It must be safe for concurrent use.
type ErrorHandler func(ctx context.Context, req Request, err error) Error

// DefaultErrorHandler sends an error carrying an Error verbatim and reports anything else as an
// Internal error carrying its message. Servers that must not leak internals
// install their own.
func DefaultErrorHandler(_ context.Context, _ Request, err error) Error {
	if e, ok := FromError(err); ok {
		return e
	}
	return NewError(CodeInternalError, err.Error())
}

// chain wraps h with mw, applying mw[0] outermost.
func chain(h RawHandler, mw []Middleware) RawHandler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// BatchMode selects how ServeMessage processes the elements of a batch.
type BatchMode int

const (
	// BatchSequential serves one element at a time, in order. The default.
	BatchSequential BatchMode = iota
	// BatchConcurrent serves every request in its own goroutine, all at once.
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

// Server is a registry of JSON-RPC methods that dispatches requests to them.
// It is safe for concurrent use once its methods are registered; the
// handlers, middleware, and ErrorHandler it runs must be too.
type Server struct {
	mu           sync.RWMutex
	methods      map[string]RawHandler
	middleware   []Middleware
	errorHandler ErrorHandler
	// opts governs params and results, never the envelope. Nil means json/v2's
	// defaults.
	opts json.Options
	// maxBatch caps the elements in one batch; 0 means no limit.
	maxBatch int
	// batchMode selects sequential or concurrent batch processing.
	batchMode BatchMode
}

// DefaultMaxBatchSize is the batch size limit NewServer installs.
// SetMaxBatchSize changes it; SetMaxBatchSize(0) removes it.
const DefaultMaxBatchSize = 100

func NewServer() *Server {
	return &Server{
		methods:      map[string]RawHandler{},
		errorHandler: DefaultErrorHandler,
		maxBatch:     DefaultMaxBatchSize,
	}
}

// Use appends server-wide middleware, outside any per-method middleware.
// Panics once any method is registered.
func (s *Server) Use(mw ...Middleware) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.methods) > 0 {
		panic("jsonrpc: Use must be called before registering methods")
	}
	s.middleware = append(s.middleware, mw...)
}

// SetOptions installs json/v2 options for params into P and R into the result,
// never the envelope. Later calls replace earlier ones. Panics once any method
// is registered; for one method use Raw(fn, opts) with RegisterRaw.
func (s *Server) SetOptions(opts ...json.Options) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.methods) > 0 {
		panic("jsonrpc: SetOptions must be called before registering methods")
	}
	s.opts = json.JoinOptions(opts...)
}

// SetErrorHandler replaces DefaultErrorHandler. Panics once any method is
// registered, or on nil.
func (s *Server) SetErrorHandler(h ErrorHandler) {
	if h == nil {
		panic("jsonrpc: SetErrorHandler requires a non-nil handler")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.methods) > 0 {
		panic("jsonrpc: SetErrorHandler must be called before registering methods")
	}
	s.errorHandler = h
}

// SetMaxBatchSize limits the number of elements in a batch. It defaults to
// DefaultMaxBatchSize; 0 means no limit. A larger batch is answered with one Invalid Request error,
// like an empty batch, and no handler runs. Panics once any method is
// registered, or on n < 0.
func (s *Server) SetMaxBatchSize(n int) {
	if n < 0 {
		panic("jsonrpc: SetMaxBatchSize requires n >= 0")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.methods) > 0 {
		panic("jsonrpc: SetMaxBatchSize must be called before registering methods")
	}
	s.maxBatch = n
}

// SetBatchMode selects how the elements of a batch are processed; the default
// is BatchSequential. Under BatchConcurrent every element, notifications
// included, runs in its own goroutine, all at once, so the SetMaxBatchSize
// limit bounds how many run at once; responses keep the batch's order. Panics once any method is registered, or on an unknown mode.
func (s *Server) SetBatchMode(m BatchMode) {
	if m != BatchSequential && m != BatchConcurrent {
		panic(fmt.Sprintf("jsonrpc: SetBatchMode: unknown mode %v", m))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.methods) > 0 {
		panic("jsonrpc: SetBatchMode must be called before registering methods")
	}
	s.batchMode = m
}

// handleError runs the ErrorHandler.
func (s *Server) handleError(ctx context.Context, req Request, err error) Error {
	s.mu.RLock()
	h := s.errorHandler
	s.mu.RUnlock()
	return h(ctx, req, err)
}

// RegisterRaw installs h under name, wrapped with mw (mw[0] outermost) and then
// the server-wide middleware. Panics if name is taken.
func (s *Server) RegisterRaw(name string, h RawHandler, mw ...Middleware) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registerRaw(name, h, mw)
}

// registerRaw is RegisterRaw with mu held.
func (s *Server) registerRaw(name string, h RawHandler, mw []Middleware) {
	// Serve rejects an empty method before the lookup, so such a handler could
	// never run.
	if name == "" {
		panic("jsonrpc: method name must not be empty")
	}
	if _, dup := s.methods[name]; dup {
		panic(fmt.Sprintf("jsonrpc: method %q already registered", name))
	}
	s.methods[name] = chain(chain(h, mw), s.middleware)
}

// Register installs Raw(fn, s.opts) under name; see RegisterRaw.
func (s *Server) Register[P, R any](name string, fn Handler[P, R], mw ...Middleware) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registerRaw(name, Raw(fn, s.opts), mw)
}

// Serve dispatches one request. A notification runs but returns the zero
// Response. Handler panics are not recovered.
func (s *Server) Serve(ctx context.Context, req Request) Response {
	id := req.ID()
	if req.JSONRPC() != Version {
		return NewErrorResponse(s.handleError(ctx, req, NewError(CodeInvalidRequest, `jsonrpc must be "2.0"`).Err()), id)
	}
	if req.Method() == "" {
		return NewErrorResponse(s.handleError(ctx, req, NewError(CodeInvalidRequest, "missing method").Err()), id)
	}

	s.mu.RLock()
	h, ok := s.methods[req.Method()]
	s.mu.RUnlock()
	if !ok {
		// The spec forbids replying to a notification, even an unknown method.
		if req.IsNotification() {
			return Response{}
		}
		return NewErrorResponse(s.handleError(ctx, req, NewError(CodeMethodNotFound, "method not found: "+req.Method()).Err()), id)
	}

	result, err := h(ctx, req)
	// A result that is not JSON could not be marshaled into a response, so it
	// is the handler's failure, reported like any other.
	if err == nil && len(result) > 0 && !result.IsValid() {
		err = fmt.Errorf("jsonrpc: method %q returned a result that is not valid JSON", req.Method())
	}
	if req.IsNotification() {
		// No reply, but the ErrorHandler still runs so it can log.
		if err != nil {
			s.handleError(ctx, req, err)
		}
		return Response{}
	}
	if err != nil {
		return NewErrorResponse(s.handleError(ctx, req, err), id)
	}
	// A nil result becomes JSON null; the spec requires the member.
	return NewSuccessResponse(result, id)
}

// ServeMessage parses one JSON-RPC message, dispatches it, and returns the
// response bytes; a notification yields (nil, nil). Batches are dispatched
// element by element; one of only notifications yields (nil, nil), and an
// empty one, or one over the SetMaxBatchSize limit, is an Invalid Request.
// SetBatchMode decides whether elements run one at a time or concurrently;
// either way responses keep the batch's order. JSON-RPC errors are returned
// in-band; the error return is for response marshaling failures.
//
// Handler panics are not recovered. Under BatchConcurrent a panic in one
// element is re-raised on the calling goroutine, wrapped with the stack of the
// goroutine that panicked, once the other elements finish.
func (s *Server) ServeMessage(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	if data.Kind() != '[' {
		resp := s.decodeAndServe(ctx, data)
		if resp.IsZero() {
			return nil, nil
		}
		return marshalResponse(resp)
	}
	elems, err := s.splitBatch(data)
	if err != nil {
		// A batch-level failure has no request to blame and no id to echo.
		return marshalResponse(NewErrorResponse(s.handleError(ctx, Request{}, err), ID{}))
	}
	responses := s.serveBatch(ctx, elems)
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// serveBatch serves each element under the server's BatchMode and returns the
// non-zero responses in batch order.
func (s *Server) serveBatch(ctx context.Context, elems []jsontext.Value) []Response {
	s.mu.RLock()
	mode := s.batchMode
	s.mu.RUnlock()

	results := make([]Response, len(elems))
	if mode == BatchConcurrent && len(elems) > 1 {
		s.serveConcurrent(ctx, elems, results)
	} else {
		for i, elem := range elems {
			results[i] = s.decodeAndServe(ctx, elem)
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

// serveConcurrent fills results[i] for elems[i], one goroutine per element,
// all running at once. A panic stops only its own
// element; the first is re-raised here after every element finishes, so it
// reaches the caller's recover rather than crashing the process.
func (s *Server) serveConcurrent(ctx context.Context, elems []jsontext.Value, results []Response) {
	var (
		wg      sync.WaitGroup
		panicMu sync.Mutex
		pe      *panicError
	)
	for i, elem := range elems {
		wg.Go(func() {
			defer func() {
				if v := recover(); v != nil {
					panicMu.Lock()
					if pe == nil {
						pe = &panicError{value: v, stack: debug.Stack()}
					}
					panicMu.Unlock()
				}
			}()
			results[i] = s.decodeAndServe(ctx, elem)
		})
	}
	wg.Wait()
	if pe != nil {
		panic(pe)
	}
}

// panicError carries a panic from a batch goroutine to the goroutine that called
// ServeMessage, with that goroutine's stack, which the re-panic would lose.
type panicError struct {
	value any
	stack []byte
}

func (p *panicError) Error() string {
	return fmt.Sprintf("jsonrpc: batch handler panicked: %v\n\n%s", p.value, p.stack)
}

// Unwrap exposes a panic value that is itself an error.
func (p *panicError) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

// decodeAndServe decodes one encoded request, a whole message or one batch
// element, and serves it. A decode failure becomes an error Response.
func (s *Server) decodeAndServe(ctx context.Context, data jsontext.Value) Response {
	var req Request
	if err := s.decode(data, &req); err != nil {
		// An id read before the failure lets the client correlate.
		id := req.ID()
		return NewErrorResponse(s.handleError(ctx, req, classifyDecodeError(err).Err()), id)
	}
	return s.Serve(ctx, req)
}

// splitBatch splits a batch into its encoded elements. A failure of the batch
// as a whole (malformed JSON, empty, over the limit) is an error carrying an
// Error. The split tolerates duplicate names so a duplicate inside an element
// is that element's error.
func (s *Server) splitBatch(data jsontext.Value) ([]jsontext.Value, error) {
	var elems []jsontext.Value
	if err := json.Unmarshal(data, &elems, jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, NewError(CodeParseError, err.Error()).Err()
	}
	if len(elems) == 0 {
		return nil, NewError(CodeInvalidRequest, "empty batch").Err()
	}
	s.mu.RLock()
	limit := s.maxBatch
	s.mu.RUnlock()
	if limit > 0 && len(elems) > limit {
		return nil, NewError(CodeInvalidRequest, fmt.Sprintf("batch of %d exceeds limit of %d", len(elems), limit)).Err()
	}
	return elems, nil
}

// decode reads one encoded request. The server's options are payload-only, so the
// envelope always decodes its own way.
func (s *Server) decode(data jsontext.Value, req *Request) error {
	return json.Unmarshal(data, req)
}

// classifyDecodeError: an Error wins; malformed JSON is a Parse error; the
// rest is Invalid Request.
func classifyDecodeError(err error) Error {
	if e, ok := FromError(err); ok {
		return e
	}
	if isSyntaxError(err) {
		return NewError(CodeParseError, err.Error())
	}
	// Drop json/v2's *SemanticError framing; the client wants the cause.
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.Err != nil {
		err = se.Err
	}
	return NewError(CodeInvalidRequest, err.Error())
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}
