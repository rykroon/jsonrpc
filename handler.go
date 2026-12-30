package jsonrpc

type Handler interface {
	ServeJSONRPC(w ResponseWriter, req *Request)
}

type HandlerFunc func(ResponseWriter, *Request)

func (f HandlerFunc) ServeJSONRPC(w ResponseWriter, req *Request) {
	f(w, req)
}
