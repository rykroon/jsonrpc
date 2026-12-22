package jsonrpc

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// Sender round-trips one encoded JSON-RPC message, a request or a batch, over
// a transport and returns the reply's bytes. A nil or empty reply means no
// response, as for a notification. The error is for transport failures only;
// the Client decodes and checks the reply. Send must not modify msg or keep it
// after returning.
type Sender interface {
	Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// SenderFunc adapts a plain function into a Sender, mirroring net/http's
// Handler / HandlerFunc.
type SenderFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f SenderFunc) Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

// Sender returns a Sender that dispatches directly to s.ServeMessage, for a
// client and server in the same process.
func (s *Server) Sender() Sender {
	return SenderFunc(s.ServeMessage)
}

// Client wraps a Sender. It encodes every request and decodes every reply;
// Call and Notify also marshal params, generate ids, and decode results. Send
// is the escape hatch for pre-built Request values.
type Client struct {
	sender Sender

	mu    sync.Mutex
	opts  json.Options
	idGen func() ID
	used  bool
}

func NewClient(sender Sender) *Client {
	return &Client{sender: sender, idGen: counterIDs()}
}

// counterIDs returns a generator of the ids 1, 2, 3, ..., safe for concurrent
// use.
func counterIDs() func() ID {
	var n atomic.Int64
	return func() ID { return IntID(n.Add(1)) }
}

// SetOptions installs json/v2 options for the params Call and Notify marshal
// and the result Call decodes, mirroring Server.SetOptions. Later calls replace
// earlier ones. Panics once Call or Notify has run. Send is unaffected, as its
// Request is already built.
func (c *Client) SetOptions(opts ...json.Options) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used {
		panic("jsonrpc: SetOptions must be called before Call or Notify")
	}
	c.opts = json.JoinOptions(opts...)
}

// SetIDGenerator installs gen as the source of the ids Call sends, in place of
// the default counter (1, 2, 3, ...). gen must be safe for concurrent use if
// Call is, and should return a StringID or IntID that is unique among the
// client's in-flight calls; Call fails on a zero, null, or fractional id. A nil
// gen restores the counter. Panics once Call or Notify has run.
func (c *Client) SetIDGenerator(gen func() ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used {
		panic("jsonrpc: SetIDGenerator must be called before Call or Notify")
	}
	if gen == nil {
		gen = counterIDs()
	}
	c.idGen = gen
}

// config returns the client's options and id generator, closing them to
// further SetOptions and SetIDGenerator.
func (c *Client) config() (json.Options, func() ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.used = true
	return c.opts, c.idGen
}

// errEmptyMethod is what Call and Notify return rather than send a request
// every server must reject.
var errEmptyMethod = errors.New("jsonrpc: method must not be empty")

// newID returns the next id from gen, checking it is one a client may send.
func newID(gen func() ID) (ID, error) {
	id := gen()
	if !id.isClientID() {
		if id.IsZero() {
			return ID{}, errors.New("jsonrpc: id generator returned a zero ID")
		}
		return ID{}, fmt.Errorf("jsonrpc: id generator returned %s; want a string or integer", id)
	}
	return id, nil
}

// Call sends method with params and decodes the result into result, unless
// result is nil. A server-reported error can be recovered with FromError; a
// reply that does not answer this call wraps ErrInvalidResponse.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	opts, gen := c.config()
	if method == "" {
		return errEmptyMethod
	}
	p, err := NewParams(params, opts)
	if err != nil {
		return err
	}
	id, err := newID(gen)
	if err != nil {
		return err
	}
	resp, err := c.roundTrip(ctx, NewRequest(method, p, id))
	if err != nil {
		return err
	}
	if resp.IsZero() {
		return invalidResponse("no response for call %q", method)
	}
	// Another call's result must not decode as this one's. A null id is
	// allowed on an error: the server could not read ours.
	rpcErr, isErr := resp.Error()
	if resp.ID() != id && !(resp.ID().IsNull() && isErr) {
		return invalidResponse("id %s does not match request id %s for call %q", resp.ID(), id, method)
	}
	if isErr {
		return rpcErr.Err()
	}
	return resp.DecodeResult(result, opts)
}

// Notify sends a notification: the server dispatches method but produces no
// response. The error reports an empty method, params that cannot be
// marshaled, or a transport failure.
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	opts, _ := c.config()
	if method == "" {
		return errEmptyMethod
	}
	p, err := NewParams(params, opts)
	if err != nil {
		return err
	}
	_, err = c.roundTrip(ctx, NewNotification(method, p))
	return err
}

// Send encodes req, sends it via the Sender, and decodes the reply.
// Server-reported errors appear in Response.Error, not in the error return. A
// notification gets the zero Response, as does a call the transport returned
// no reply for.
func (c *Client) Send(ctx context.Context, req Request) (Response, error) {
	return c.roundTrip(ctx, req)
}

// roundTrip encodes req, sends it, and decodes the reply. The envelope's form
// is fixed, so no client options apply. A notification's reply is ignored; an
// empty reply is the zero Response. Malformed JSON is a syntax error; any
// other reply that is not one response wraps ErrInvalidResponse.
func (c *Client) roundTrip(ctx context.Context, req Request) (Response, error) {
	reply, err := c.encodeAndSend(ctx, req)
	if err != nil {
		return Response{}, err
	}
	// The spec forbids replying to a notification; a reply anyway is ignored.
	if req.IsNotification() || len(reply) == 0 {
		return Response{}, nil
	}
	var resp Response
	if err := json.Unmarshal(reply, &resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

// SendBatch encodes reqs as one batch, sends it via the Sender, and decodes
// the reply; pass a RequestBatch as c.SendBatch(ctx, b...). Look responses up
// with ResponseBatch.Get or DecodeResult. Like Send, it checks no methods or
// id kinds and applies no client options, but it refuses an empty batch and
// duplicate ids before sending.
//
// A batch of only notifications returns nil, as does an empty reply. A batch
// the server rejects as a whole (over its size limit, say) is answered with a
// single error response, returned as an error that FromError recovers. Any
// other reply that is not an array of responses wraps ErrInvalidResponse, or
// is a syntax error if it is not JSON.
func (c *Client) SendBatch(ctx context.Context, reqs ...Request) (ResponseBatch, error) {
	if len(reqs) == 0 {
		return nil, errors.New("jsonrpc: batch must not be empty")
	}
	calls := false
	seen := make(map[ID]bool, len(reqs))
	for _, req := range reqs {
		if req.IsNotification() {
			continue
		}
		calls = true
		if seen[req.ID()] {
			return nil, fmt.Errorf("jsonrpc: duplicate id %s in batch", req.ID())
		}
		seen[req.ID()] = true
	}

	reply, err := c.encodeAndSend(ctx, reqs)
	if err != nil {
		return nil, err
	}
	// The spec forbids replying to only notifications; a reply anyway is ignored.
	if !calls || len(reply) == 0 {
		return nil, nil
	}
	// Kind reads the first byte, so skip any leading whitespace.
	if jsontext.Value(bytes.TrimLeft(reply, " \t\r\n")).Kind() != '{' {
		return DecodeResponses(reply)
	}
	// A batch rejected as a whole gets one error response, not an array.
	var resp Response
	if err := json.Unmarshal(reply, &resp); err != nil {
		return nil, err
	}
	if rpcErr, isErr := resp.Error(); isErr {
		return nil, rpcErr.Err()
	}
	return nil, invalidResponse("single response to a batch")
}

// encodeAndSend encodes v, a Request or a batch of them, and sends it.
func (c *Client) encodeAndSend(ctx context.Context, v any) (jsontext.Value, error) {
	msg, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("jsonrpc: encode request: %w", err)
	}
	return c.sender.Send(ctx, msg)
}
