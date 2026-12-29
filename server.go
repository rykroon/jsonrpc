package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
)

// Server combines the three layers into one: a MessageHandler that decodes
// messages, middleware ending in an ErrorHandler, and a MethodDispatcher. It is
// safe for concurrent use once its methods are registered.
type Server struct {
	dispatcher   MethodDispatcher
	middleware   []Middleware
	errorHandler ErrorHandler
	// opts governs params and results, never the envelope. Nil means json/v2's
	// defaults.
	opts json.Options
	// messages passes each request to the dispatcher wrapped in middleware and,
	// outermost, the error handler; see build.
	messages messageHandler
}

var (
	_ MessageHandler = (*Server)(nil)
	_ RequestHandler = (*Server)(nil)
)

func NewServer() *Server {
	s := &Server{
		dispatcher:   MethodDispatcher{},
		errorHandler: DefaultErrorHandler,
		messages:     messageHandler{maxBatch: DefaultMaxBatchSize},
	}
	s.build()
	return s
}

// build assembles the request stack.
func (s *Server) build() {
	h := chain(s.dispatcher, s.middleware)
	s.messages.next = ErrorHandlerMiddleware(s.errorHandler)(h)
}

// mustConfigure panics if a method is already registered.
func (s *Server) mustConfigure(name string) {
	if len(s.dispatcher) > 0 {
		panic("jsonrpc: " + name + " must be called before registering methods")
	}
}

// Use appends middleware around the method lookup; the first is outermost, just
// inside the ErrorHandler. It runs for every valid request, unknown methods
// included, and sees their error. Passing next a Request with another method
// reroutes the call. Panics once any method is registered.
func (s *Server) Use(mw ...Middleware) {
	s.mustConfigure("Use")
	s.middleware = append(s.middleware, mw...)
	s.build()
}

// SetOptions installs json/v2 options for params into P and R into the result,
// never the envelope. Later calls replace earlier ones. Panics once any method
// is registered; for one method pass options to Register.
func (s *Server) SetOptions(opts ...json.Options) {
	s.mustConfigure("SetOptions")
	s.opts = json.JoinOptions(opts...)
}

// SetErrorHandler replaces DefaultErrorHandler. Panics once any method is
// registered, or on nil.
func (s *Server) SetErrorHandler(h ErrorHandler) {
	if h == nil {
		panic("jsonrpc: SetErrorHandler requires a non-nil handler")
	}
	s.mustConfigure("SetErrorHandler")
	s.errorHandler = h
	s.build()
}

// SetMaxBatchSize limits the elements in a batch (default DefaultMaxBatchSize;
// 0 means no limit). A larger batch gets one Invalid Request error and no
// handler runs. Panics once a method is registered, or on n < 0.
func (s *Server) SetMaxBatchSize(n int) {
	if n < 0 {
		panic("jsonrpc: SetMaxBatchSize requires n >= 0")
	}
	s.mustConfigure("SetMaxBatchSize")
	s.messages.maxBatch = n
}

// SetBatchMode sets how batch elements run (default BatchSequential).
// Responses keep the batch's order in either mode. Panics once a method is
// registered, or on an unknown mode.
func (s *Server) SetBatchMode(m BatchMode) {
	if m != BatchSequential && m != BatchConcurrent {
		panic(fmt.Sprintf("jsonrpc: SetBatchMode: unknown mode %v", m))
	}
	s.mustConfigure("SetBatchMode")
	s.messages.batchMode = m
}

// Register installs fn under name with the server's options, then opts, which
// win where they overlap; see MethodDispatcher.Register. Panics if name is taken
// or empty.
func (s *Server) Register[P, R any](name string, fn Handler[P, R], opts ...json.Options) {
	s.dispatcher.Register(name, fn, json.JoinOptions(s.opts, json.JoinOptions(opts...)))
}

// HandleRequest runs one decoded request through the ErrorHandler, middleware,
// and method. Every failure comes back as an error Response, so the error is
// always nil. A notification gets a Response too, which must not be sent.
//
// HandleMessage does the checking on either side: called directly,
// HandleRequest does not validate req or what middleware returned. For a
// failure's Go error, call a MethodDispatcher instead. Panics are not recovered.
func (s *Server) HandleRequest(ctx context.Context, req Request) (Response, error) {
	return s.messages.next.HandleRequest(ctx, req)
}

// HandleMessage decodes one message, a request or a batch, handles it, and
// returns the response bytes, or nil if there is nothing to send (only
// notifications). Every failure is answered in-band; the error return is for
// marshaling failures.
//
// Only a valid request reaches middleware and the ErrorHandler. Otherwise the
// reply is made here: malformed JSON is a Parse error, and an invalid request
// or an empty or oversized batch is an Invalid Request. Middleware that returns
// no Response, or a result that is not JSON, is answered with an Internal error.
//
// Handler panics are not recovered. Under BatchConcurrent, a panic is
// re-raised on the caller's goroutine once the other elements finish.
func (s *Server) HandleMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return s.messages.HandleMessage(ctx, msg)
}
