package jsonrpc

import (
	"fmt"
	"sync"
)

type Mux struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

func NewMux() *Mux {
	return &Mux{
		handlers: make(map[string]Handler),
	}
}

func (m *Mux) Handle(method string, handler Handler) {
	// add other checks
	m.handlers[method] = handler
}

func (m *Mux) HandleFunc(method string, handler func(ResponseWriter, *Request)) {
	m.Handle(method, HandlerFunc(handler))
}

func (m *Mux) Handler(req *Request) Handler {
	h, ok := m.handlers[req.Method]
	if !ok {
		return HandlerFunc(methodNotFoundHandler)
	}
	return h
}

func (m *Mux) ServeJSONRPC(w ResponseWriter, req *Request) {
	m.Handler(req).ServeJSONRPC(w, req)
}

func methodNotFoundHandler(w ResponseWriter, req *Request) {
	w.WriteError(CodeMethodNotFound, fmt.Sprintf("method '%s' not found", req.Method), nil)
}
