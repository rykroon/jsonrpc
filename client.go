package jsonrpc

import "encoding/json/jsontext"

type RoundTripper interface {
	RoundTrip(*Request) (*Response, error)
}

type Client struct {
	Transport RoundTripper
}

func (c *Client) Do(req *Request) (*Response, error) {
	// make sure request is valid?
	return c.Transport.RoundTrip(req)
}

func (c *Client) Call(method string, params any, id ID, opts ...jsontext.Options) (*Response, error) {
	req, err := NewRequest(method, params, id, opts...)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

func (c *Client) Notify(method string, params any, opts ...jsontext.Options) error {
	req, err := NewRequest(method, params, ID{}, opts...)
	if err != nil {
		return err
	}
	_, err = c.Do(req)
	return err
}
