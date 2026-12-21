package jsonrpchttp

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"

	"github.com/rykroon/jsonrpc"
)

var _ jsonrpc.Sender = (*Sender)(nil)

// Sender is a jsonrpc.Sender over HTTP: each Send POSTs the encoded message to
// URL and returns the reply body, or nil for 204 No Content. The jsonrpc.Client
// decodes the reply. For custom headers or authentication, give Client a
// Transport that adds them, or wrap this Sender in a jsonrpc.SenderFunc.
type Sender struct {
	// URL is the JSON-RPC endpoint. Required.
	URL string

	// Client is the HTTP client used for round-trips. Nil means
	// http.DefaultClient.
	Client *http.Client
}

// Send implements jsonrpc.Sender.
func (s *Sender) Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(msg))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// A non-2xx reply (proxy 502, server 500, ...) carries no JSON-RPC
	// response; surface it as a transport error, not a decode failure.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("jsonrpchttp: unexpected HTTP status %s", resp.Status)
	}

	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}

	// Read the body fully so the underlying connection can be reused.
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("jsonrpchttp: read response: %w", err)
	}
	return data, nil
}
