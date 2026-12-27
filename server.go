package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
)

// Handler is a typed method: decoded params P in, result R or an error out.
type Handler[P, R any] func(context.Context, P) (R, error)

// RawHandler takes a request with its params undecoded and returns result bytes
// or an error; the version and method are already checked. A nil result is
// sent as null, invalid JSON is an error, and Serve returns errors unchanged.
// Middleware passing next a modified Request cannot change dispatch or the
// response id. Must be safe for concurrent use.
type RawHandler func(ctx context.Context, req Request) (jsontext.Value, error)

// MessageServer serves one encoded JSON-RPC message, a request or a batch,
// and returns the reply's bytes, or nil if there is nothing to send. It is the
// server-side mirror of Sender: transports such as jsonrpchttp.Handler hand
// each message they receive to one. *Server implements it; wrap one to add
// message-level behaviour such as logging raw traffic.
type MessageServer interface {
	ServeMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// MessageServerFunc adapts a plain function into a MessageServer, mirroring
// SenderFunc.
type MessageServerFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f MessageServerFunc) ServeMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

var _ MessageServer = (*Server)(nil)

// Middleware wraps a RawHandler; mw[0] is outermost.
type Middleware func(next RawHandler) RawHandler

// ErrorHandler turns any error into the Error sent back. ServeMessage calls it
// once per failure, after all middleware; Serve does not call it. req is zero
// if nothing decoded and may be partial after a failed decode. It also runs for
// notifications, so failures can be logged. Must be safe for concurrent use.
type ErrorHandler func(ctx context.Context, req Request, err error) Error

// DefaultErrorHandler sends a *ParamsError as Invalid params with its cause's
// message, an Error carried by err as-is, and anything else as an Internal
// error with err's message. Install your own to avoid leaking internals.
func DefaultErrorHandler(_ context.Context, _ Request, err error) Error {
	// Before FromError, which would find an Error from P's unmarshaler and send
	// it with its own code.
	if pe, ok := errors.AsType[*ParamsError](err); ok {
		return NewError(CodeInvalidParams, pe.Err.Error())
	}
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

// Server is a registry of JSON-RPC methods that dispatches requests to them.
// It is safe for concurrent use once its methods are registered.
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

// DefaultMaxBatchSize is NewServer's batch size limit.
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

// SetMaxBatchSize limits the elements in a batch (default DefaultMaxBatchSize;
// 0 means no limit). A larger batch gets one Invalid Request error and no
// handler runs. Panics once a method is registered, or on n < 0.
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

// SetBatchMode sets how batch elements run (default BatchSequential).
// Responses keep the batch's order in either mode. Panics once a method is
// registered, or on an unknown mode.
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

// Serve dispatches one request. A failure is returned as the error it was, with
// the zero Response: Serve does not run the ErrorHandler, ServeMessage does. The
// server's own rejections carry an Error for FromError to recover. A
// notification runs but returns the zero Response, and its failure is still
// returned. Handler panics are not recovered.
//
// A direct caller builds the error reply itself, with NewErrorResponse. The
// spec forbids one for a notification, but a request that is invalid (wrong
// version or no method) is answered even without an id.
func (s *Server) Serve(ctx context.Context, req Request) (Response, error) {
	if err := checkRequest(req); err != nil {
		return Response{}, err
	}

	s.mu.RLock()
	h, ok := s.methods[req.Method()]
	s.mu.RUnlock()
	if !ok {
		return Response{}, NewError(CodeMethodNotFound, "method not found: "+req.Method()).Err()
	}

	result, err := h(ctx, req)
	if err != nil {
		return Response{}, err
	}
	// A result that is not JSON could not be marshaled into a response, so it
	// is the handler's failure, reported like any other.
	if len(result) > 0 && !result.IsValid() {
		return Response{}, fmt.Errorf("jsonrpc: method %q returned a result that is not valid JSON", req.Method())
	}
	if req.IsNotification() {
		return Response{}, nil
	}
	// A nil result becomes JSON null; the spec requires the member.
	return NewSuccessResponse(result, req.ID()), nil
}

// checkRequest reports a decoded request that is not a valid one, as an error
// carrying an Invalid Request Error.
func checkRequest(req Request) error {
	if req.JSONRPC() != Version {
		return NewError(CodeInvalidRequest, `jsonrpc must be "2.0"`).Err()
	}
	if req.Method() == "" {
		return NewError(CodeInvalidRequest, "missing method").Err()
	}
	return nil
}

// ServeMessage decodes one message, a request or a batch, serves it, and
// returns the response bytes, or nil if there is nothing to send (only
// notifications). An empty or oversized batch is one Invalid Request. Every
// failure goes through the ErrorHandler and is returned in-band; the error
// return is for marshaling failures.
//
// Handler panics are not recovered. Under BatchConcurrent, a panic is
// re-raised on the caller's goroutine once the other elements finish.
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
		return marshalResponse(s.errorResponse(ctx, Request{}, err))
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

// serveConcurrent serves each element in its own goroutine. The first panic
// value is re-raised after all finish, so it reaches the caller instead of
// crashing the process.
func (s *Server) serveConcurrent(ctx context.Context, elems []jsontext.Value, results []Response) {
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
			results[i] = s.decodeAndServe(ctx, elem)
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
}

// decodeAndServe decodes one encoded request, a whole message or one batch
// element, and serves it. It is where a request's error, from the decode or
// from Serve, goes to the ErrorHandler and becomes an error Response.
func (s *Server) decodeAndServe(ctx context.Context, data jsontext.Value) Response {
	var req Request
	if err := s.decode(data, &req); err != nil {
		// An id read before the failure lets the client correlate.
		return s.errorResponse(ctx, req, classifyDecodeError(err).Err())
	}
	resp, err := s.Serve(ctx, req)
	if err == nil {
		return resp
	}
	// Only a valid request without an id is a notification; an invalid one is
	// answered with a null id.
	if req.IsNotification() && checkRequest(req) == nil {
		// No reply, but the ErrorHandler still runs so it can log.
		s.handleError(ctx, req, err)
		return Response{}
	}
	return s.errorResponse(ctx, req, err)
}

// errorResponse runs the ErrorHandler and builds the reply to req from it.
func (s *Server) errorResponse(ctx context.Context, req Request, err error) Response {
	return NewErrorResponse(s.handleError(ctx, req, err), req.ID())
}

// splitBatch splits a batch into its elements. A whole-batch failure
// (malformed, empty, over the limit) is an error carrying an Error. Duplicate
// names are allowed here so they fail per element.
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

// decode reads one request. Server options never apply to the envelope.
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
