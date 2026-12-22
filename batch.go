package jsonrpc

import "encoding/json/v2"

// RequestBatch is a batch of requests to send with Client.SendBatch, as
// c.SendBatch(ctx, b...). Build each Request with NewRequest or
// NewNotification; the ids are yours to choose, and must differ.
type RequestBatch []Request

// AddRequest appends req to the batch.
func (b *RequestBatch) AddRequest(req Request) {
	*b = append(*b, req)
}

// ResponseBatch is the reply to a batch: the responses in the order the
// server sent them, which need not match the requests'. Notifications have
// none. An error response with a null id answers an element the server could
// not read; no id finds it, so it shows up only when ranging over the batch.
type ResponseBatch []Response

// Get returns the response with the given id. A zero id finds nothing.
func (b ResponseBatch) Get(id ID) (Response, bool) {
	if id.IsZero() {
		return Response{}, false
	}
	for _, resp := range b {
		if resp.ID() == id {
			return resp, true
		}
	}
	return Response{}, false
}

// DecodeResult finds the response to id and decodes its result into into
// under opts, unless into is nil, as Client.Call does for one call. A missing
// response wraps ErrInvalidResponse; a server-reported error is returned as
// one that FromError recovers.
func (b ResponseBatch) DecodeResult(id ID, into any, opts ...json.Options) error {
	resp, ok := b.Get(id)
	if !ok {
		return invalidResponse("no response for id %s", id)
	}
	if rpcErr, isErr := resp.Error(); isErr {
		return rpcErr.Err()
	}
	return resp.DecodeResult(into, opts...)
}
