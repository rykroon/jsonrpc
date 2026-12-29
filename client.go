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

// Sender sends an encoded message over a transport and returns the reply's
// bytes; nil means no response. The error is for transport failures. Send must
// not modify or retain msg.
type Sender interface {
	Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// SenderFunc adapts a function into a Sender.
type SenderFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f SenderFunc) Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

// Sender returns an in-process Sender that calls s.HandleMessage.
func (s *Server) Sender() Sender {
	return SenderFunc(s.HandleMessage)
}

// Client encodes requests, sends them via a Sender, and decodes the replies.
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

// counterIDs returns a concurrency-safe generator of 1, 2, 3, ...
func counterIDs() func() ID {
	var n atomic.Int64
	return func() ID { return IntID(n.Add(1)) }
}

// SetOptions sets the json/v2 options Call and Notify use for params and
// results, replacing earlier ones. Send ignores them. Panics once Call or
// Notify has run.
func (c *Client) SetOptions(opts ...json.Options) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used {
		panic("jsonrpc: SetOptions must be called before Call or Notify")
	}
	c.opts = json.JoinOptions(opts...)
}

// SetIDGenerator replaces the default counter (1, 2, 3, ...) that supplies
// Call's ids; nil restores it. gen should return a unique StringID or IntID and
// be safe for concurrent use. Panics once Call or Notify has run.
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

// errEmptyMethod: every server would reject an empty method.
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

// Call sends method with params and decodes the result into result, if
// non-nil. A server error is recoverable with FromError; a reply that does not
// answer this call wraps ErrInvalidResponse.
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
	resp, err := c.Send(ctx, NewRequest(method, p, id))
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

// Notify sends a notification, which gets no response.
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	opts, _ := c.config()
	if method == "" {
		return errEmptyMethod
	}
	p, err := NewParams(params, opts)
	if err != nil {
		return err
	}
	_, err = c.Send(ctx, NewNotification(method, p))
	return err
}

// Send sends a pre-built Request and returns the Response as is; server errors
// are in Response.Error. A notification, or no reply, gives the zero Response.
func (c *Client) Send(ctx context.Context, req Request) (Response, error) {
	reply, err := c.encodeAndSend(ctx, req)
	if err != nil {
		return Response{}, err
	}
	// Notifications get no reply; ignore one sent anyway.
	if req.IsNotification() || len(reply) == 0 {
		return Response{}, nil
	}
	var resp Response
	if err := json.Unmarshal(reply, &resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

// SendBatch sends reqs as one batch; pass a RequestBatch as b... . It refuses
// an empty batch or duplicate ids. Only notifications, or no reply, gives nil.
// A batch the server rejects as a whole returns its error, recoverable with
// FromError; a reply that is not an array of responses wraps
// ErrInvalidResponse.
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
	// Notifications get no reply; ignore one sent anyway.
	if !calls || len(reply) == 0 {
		return nil, nil
	}
	// Kind reads only the first byte.
	if jsontext.Value(bytes.TrimLeft(reply, " \t\r\n")).Kind() != '{' {
		return DecodeResponses(reply)
	}
	// A batch rejected as a whole gets a single error response.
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
