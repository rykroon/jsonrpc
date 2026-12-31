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
	if method == "" {
		panic("jsonrpc: method cannot be blank")
	}
	if handler == nil {
		panic("jsonrpc: handler cannot be nil")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.handlers == nil {
		// in case mux was instantiated with m := Mux{} instead of with NewMux()
		m.handlers = make(map[string]Handler)
	}
	if _, ok := m.handlers[method]; ok {
		panic(fmt.Sprintf("jsonrpc: method '%s' is already assigned a handler", method))
	}
	m.handlers[method] = handler
}

func (m *Mux) HandleFunc(method string, handler func(ResponseWriter, *Request)) {
	if handler == nil {
		panic("jsonrpc: handler cannot be nil")
	}
	m.Handle(method, HandlerFunc(handler))
}

func (m *Mux) Handler(req *Request) Handler {
	m.mu.RLock()
	h, ok := m.handlers[req.Method]
	m.mu.RUnlock()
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
