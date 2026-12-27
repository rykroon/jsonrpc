package jsonrpc

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"sync"
)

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
func (s *Server) ServeRequest(ctx context.Context, req Request) (Response, error) {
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
