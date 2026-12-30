package jsonrpc

import "encoding/json/jsontext"

// similar to http.RoundTripper
type RoundTripper interface {
	RoundTrip(*Request) (*Response, error)
	BatchedRoundTrip([]*Request) ([]*Response, error)
}

type Client struct {
	Transport RoundTripper
}

// similar to http.Client.Do()
func (c *Client) Send(req *Request) (*Response, error) {
	// make sure request is valid?
	return c.Transport.RoundTrip(req)
}

func (c *Client) Call(method string, params any, id ID, opts ...jsontext.Options) (*Response, error) {
	req, err := NewRequest(method, params, id, opts...)
	if err != nil {
		return nil, err
	}
	return c.Send(req)
}

func (c *Client) Notify(method string, params any, opts ...jsontext.Options) (*Response, error) {
	req, err := NewRequest(method, params, nil, opts...)
	if err != nil {
		return nil, err
	}
	return c.Send(req)
}
