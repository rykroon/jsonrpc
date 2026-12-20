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

// RawHandler takes the request, its params still undecoded, and returns result
// bytes or an error. The request has passed the server's checks: the version is
// "2.0" and the method is registered. Dispatch and the response id come from
// the request Serve received, so a Request a middleware passes to next changes
// only what the handlers after it see. A nil result is sent as null; a result
// that is not valid JSON is an error. Every error goes to the ErrorHandler.
type RawHandler func(ctx context.Context, req Request) (jsontext.Value, error)

// Middleware wraps a RawHandler. mw[0] is outermost.
type Middleware func(next RawHandler) RawHandler

// ErrorHandler turns every error the server reports, from decoding, a handler,
// or Serve itself, into the Error sent back. err may carry an Error (see
// FromError). req
// is zero when nothing could be decoded and may be partial after a failed
// decode. It also runs for notifications, whose result is discarded, so the
// failure can be logged.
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

// Server is a registry of JSON-RPC methods that dispatches requests to them.
type Server struct {
	mu           sync.RWMutex
	methods      map[string]RawHandler
	middleware   []Middleware
	errorHandler ErrorHandler
	// opts governs params and results, never the envelope. Nil means json/v2's
	// defaults.
	opts json.Options
	// Batch scheduling; see batch.go. Zero limits mean unlimited.
	batchPlanner     BatchPlanner
	batchConcurrency int
	maxBatchSize     int
}

func NewServer() *Server {
	return &Server{
		methods:      map[string]RawHandler{},
		errorHandler: DefaultErrorHandler,
		batchPlanner: Sequential(),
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
// response bytes; a notification yields (nil, nil). A batch's valid requests
// run in the order and concurrency its BatchPlanner chooses, sequentially by
// default, and its replies keep element order; one of only notifications
// yields (nil, nil), an empty one is an Invalid Request, and so is one larger
// than SetMaxBatchSize allows. A handler panic in a batch is re-raised here
// once its stage finishes. JSON-RPC errors are returned in-band; the error
// return is for response marshaling failures.
func (s *Server) ServeMessage(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	if data.Kind() == '[' {
		return s.serveBatch(ctx, data)
	}
	var req Request
	if err := s.decode(data, &req); err != nil {
		id := req.ID()
		e := s.handleError(ctx, req, classifyDecodeError(err).Err())
		// An id read before the failure lets the client correlate.
		return s.marshalMessageError(e, id)
	}
	resp := s.Serve(ctx, req)
	if resp.IsZero() {
		return nil, nil
	}
	return marshalResponse(resp)
}

// serveBatch decodes each element independently, so one bad element yields one
// error entry. The array split tolerates duplicate names so a duplicate inside
// an element is that element's error.
func (s *Server) serveBatch(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	var elems []jsontext.Value
	if err := json.Unmarshal(data, &elems, jsontext.AllowDuplicateNames(true)); err != nil {
		return s.marshalMessageError(s.handleError(ctx, Request{}, NewError(CodeParseError, err.Error()).Err()), ID{})
	}
	if len(elems) == 0 {
		return s.marshalMessageError(s.handleError(ctx, Request{}, NewError(CodeInvalidRequest, "empty batch").Err()), ID{})
	}
	s.mu.RLock()
	planner, concurrency, maxSize := s.batchPlanner, s.batchConcurrency, s.maxBatchSize
	s.mu.RUnlock()
	if maxSize > 0 && len(elems) > maxSize {
		msg := fmt.Sprintf("batch too large: %d elements, max %d", len(elems), maxSize)
		return s.marshalMessageError(s.handleError(ctx, Request{}, NewError(CodeInvalidRequest, msg).Err()), ID{})
	}

	// slots holds one reply per element, in element order. Bad elements are
	// answered now; the valid ones go to the planner, pos mapping each back to
	// its slot.
	slots := make([]Response, len(elems))
	reqs := make([]Request, 0, len(elems))
	pos := make([]int, 0, len(elems))
	for i, elem := range elems {
		var req Request
		if err := s.decode(elem, &req); err != nil {
			id := req.ID()
			e := s.handleError(ctx, req, classifyDecodeError(err).Err())
			slots[i] = NewErrorResponse(e, id)
			continue
		}
		reqs = append(reqs, req)
		pos = append(pos, i)
	}
	if len(reqs) > 0 {
		plan := planner(reqs)
		validatePlan(plan, len(reqs))
		for _, stage := range plan {
			s.runStage(ctx, stage, reqs, pos, slots, concurrency)
		}
	}

	responses := make([]Response, 0, len(slots))
	for _, resp := range slots {
		if !resp.IsZero() {
			responses = append(responses, resp)
		}
	}
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// decode reads one message. The server's options are payload-only, so the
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

// marshalMessageError writes the error for a message that never reached Serve.
func (s *Server) marshalMessageError(e Error, id ID) (jsontext.Value, error) {
	return marshalResponse(NewErrorResponse(e, id))
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}
