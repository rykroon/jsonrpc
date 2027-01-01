package jsonrpc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync/atomic"
)

// Return nil, nil for a notification, and put server errors in the Response
type RoundTripper interface {
	RoundTrip(*Request) (*Response, error)
}

type Client struct {
	Transport RoundTripper
	counter   atomic.Int64
}

func (c *Client) Do(req *Request) (*Response, error) {
	if c.Transport == nil {
		return nil, errors.New("jsonrpc: Client.Transport is nil")
	}
	return c.Transport.RoundTrip(req)
}

func (c *Client) Call(ctx context.Context, method string, params, result any, opts ...json.Options) error {
	id := IntID(c.counter.Add(1))
	req, err := NewRequest(method, params, id, opts...)
	if err != nil {
		return err
	}
	resp, err := c.Do(req.WithContext(ctx))
	if err != nil {
		return err
	}
	// the transport didn't return a response
	if resp == nil {
		return fmt.Errorf("%w: no response was returned from the server", ErrInvalidResponse)
	}
	// the response id doesn't match the request id.
	if resp.ID != id && !(resp.Error != nil && resp.ID == nullID()) {
		return fmt.Errorf("%w: id %s does not match request id %s", ErrInvalidResponse, resp.ID.id, id.id)
	}
	if resp.Error != nil {
		return resp.Error
	}
	// the response is missing a result
	if resp.Result == nil {
		return fmt.Errorf("%w: the response is missing a result", ErrInvalidResponse)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(resp.Result, result, opts...)
}

func (c *Client) Notify(ctx context.Context, method string, params any, opts ...json.Options) error {
	req, err := NewRequest(method, params, ID{}, opts...)
	if err != nil {
		return err
	}
	_, err = c.Do(req.WithContext(ctx))
	return err
}
