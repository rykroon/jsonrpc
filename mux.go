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
	return &Mux{}
}

func (m *Mux) Register(method string, handler Handler) {
	// add other checks
	m.handlers[method] = handler
}

func (m *Mux) RegisterFunc(method string, handler func(ResponseWriter, *Request)) {
	m.Register(method, HandlerFunc(handler))
}

func (m *Mux) ServeJSONRPC(w ResponseWriter, req *Request) {
	h, ok := m.handlers[req.Method]
	if !ok {
		w.WriteError(CodeMethodNotFound, fmt.Sprintf("method '%s' not found", req.Method), nil)
	}
	h.ServeJSONRPC(w, req)
}
