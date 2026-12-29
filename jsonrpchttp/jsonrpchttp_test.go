package jsonrpchttp_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rykroon/jsonrpc"
	"github.com/rykroon/jsonrpc/jsonrpchttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addOneParams is a named-params struct because the spec requires params to
// be an object or an array; a bare number is not a legal params value.
type addOneParams struct {
	N int `json:"n"`
}

func newServer(t *testing.T) *jsonrpc.Server {
	t.Helper()
	s := jsonrpc.NewServer()
	s.Register("addOne", func(_ context.Context, p addOneParams) (int, error) {
		return p.N + 1, nil
	})
	return s
}

func newTestHTTP(t *testing.T) (*httptest.Server, *jsonrpc.Client) {
	t.Helper()
	ts := httptest.NewServer(&jsonrpchttp.Handler{Server: newServer(t)})
	t.Cleanup(ts.Close)
	client := jsonrpc.NewClient(&jsonrpchttp.Sender{URL: ts.URL})
	return ts, client
}

func TestHandlerRoundTrip(t *testing.T) {
	_, client := newTestHTTP(t)

	params, err := jsonrpc.NewParams(addOneParams{N: 7})
	require.NoError(t, err)

	resp, err := client.Send(context.Background(), jsonrpc.NewRequest("addOne", params, jsonrpc.IntID(1)))
	require.NoError(t, err)
	require.False(t, resp.IsZero())
	_, isErr := resp.Error()
	require.False(t, isErr)

	var result int
	require.NoError(t, resp.DecodeResult(&result))
	assert.Equal(t, 8, result)
}

func TestHandlerRejectsNonPost(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Get(ts.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, "POST", resp.Header.Get("Allow"))
}

func TestHandlerNotificationReturns204(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Post(ts.URL, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","method":"addOne","params":{"n":1}}`))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestSenderNotificationReturnsZero(t *testing.T) {
	_, client := newTestHTTP(t)

	resp, err := client.Send(context.Background(), jsonrpc.NewNotification("addOne", jsonrpc.Params{}))
	require.NoError(t, err)
	assert.True(t, resp.IsZero())
}

func TestHandlerReturnsMethodNotFound(t *testing.T) {
	_, client := newTestHTTP(t)

	resp, err := client.Send(context.Background(), jsonrpc.NewRequest("missing", jsonrpc.Params{}, jsonrpc.StringID("x")))
	require.NoError(t, err)
	rpcErr, isErr := resp.Error()
	require.True(t, isErr)
	assert.Equal(t, jsonrpc.CodeMethodNotFound, rpcErr.Code())
}

func TestHandlerParseError(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","method":`))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestHandlerAcceptsContentTypeWithParams(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Post(ts.URL, "application/json; charset=utf-8",
		strings.NewReader(`{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1}`))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestHandlerRejectsNonJSONContentType(t *testing.T) {
	ts, _ := newTestHTTP(t)

	for _, ct := range []string{"text/plain", ""} {
		resp, err := http.Post(ts.URL, ct,
			strings.NewReader(`{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1}`))
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode, "content-type %q", ct)
	}
}

func TestHandlerEnforcesMaxBodyBytes(t *testing.T) {
	h := &jsonrpchttp.Handler{Server: newServer(t), MaxBodyBytes: 16}
	ts := httptest.NewServer(h)
	defer ts.Close()

	big := `{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1}`
	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(big))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func TestHandlerBatchRoundTrip(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(
		`[{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1},
		  {"jsonrpc":"2.0","method":"addOne","params":{"n":10},"id":2}]`))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resps, err := jsonrpc.DecodeResponses(body)
	require.NoError(t, err)
	require.Len(t, resps, 2)
	assert.JSONEq(t, "2", string(resps[0].Result()))
	assert.JSONEq(t, "11", string(resps[1].Result()))
}

func TestHandlerBatchAllNotificationsReturns204(t *testing.T) {
	ts, _ := newTestHTTP(t)

	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(
		`[{"jsonrpc":"2.0","method":"addOne","params":{"n":1}},
		  {"jsonrpc":"2.0","method":"addOne","params":{"n":2}}]`))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestSenderRejectsNon2xxStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	}))
	defer ts.Close()
	client := jsonrpc.NewClient(&jsonrpchttp.Sender{URL: ts.URL})

	resp, err := client.Send(context.Background(), jsonrpc.NewRequest("addOne", jsonrpc.Params{}, jsonrpc.IntID(1)))
	require.Error(t, err)
	assert.True(t, resp.IsZero())
	assert.Contains(t, err.Error(), "502")

	err = client.Notify(context.Background(), "addOne", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502")
}

func TestClientCallOverHTTP(t *testing.T) {
	_, client := newTestHTTP(t)

	var result int
	err := client.Call(context.Background(), "addOne", addOneParams{N: 7}, &result)
	require.NoError(t, err)
	assert.Equal(t, 8, result)
}

// A 200 reply whose body is valid JSON but not a response wraps
// ErrInvalidResponse; a body that is not JSON stays a syntax error.
func TestSenderClassifiesBadBodies(t *testing.T) {
	serve := func(body string) *jsonrpc.Client {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, body)
		}))
		t.Cleanup(ts.Close)
		return jsonrpc.NewClient(&jsonrpchttp.Sender{URL: ts.URL})
	}

	err := serve(`{"jsonrpc":"2.0","id":1}`).Call(context.Background(), "addOne", nil, nil)
	require.ErrorIs(t, err, jsonrpc.ErrInvalidResponse)

	err = serve(`<html>oops</html>`).Call(context.Background(), "addOne", nil, nil)
	require.NotErrorIs(t, err, jsonrpc.ErrInvalidResponse)
	_, isSyntax := errors.AsType[*jsontext.SyntacticError](err)
	require.True(t, isSyntax, "%v", err)
}

// A 204 to a call leaves the client with no response.
func TestSenderNoContentForCallIsInvalidResponse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	client := jsonrpc.NewClient(&jsonrpchttp.Sender{URL: ts.URL})

	err := client.Call(context.Background(), "addOne", nil, nil)
	require.ErrorIs(t, err, jsonrpc.ErrInvalidResponse)
}

// Sender moves bytes: it returns the reply body as-is, and nil on 204.
func TestSenderReturnsRawBody(t *testing.T) {
	ts, _ := newTestHTTP(t)
	sender := &jsonrpchttp.Sender{URL: ts.URL}

	reply, err := sender.Send(context.Background(),
		jsontext.Value(`{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"jsonrpc":"2.0","result":2,"id":1}`, string(reply))

	reply, err = sender.Send(context.Background(),
		jsontext.Value(`{"jsonrpc":"2.0","method":"addOne","params":{"n":1}}`))
	require.NoError(t, err)
	assert.Nil(t, reply)
}

func TestSenderSendsBatch(t *testing.T) {
	ts, _ := newTestHTTP(t)
	sender := &jsonrpchttp.Sender{URL: ts.URL}

	reply, err := sender.Send(context.Background(), jsontext.Value(
		`[{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1},
		  {"jsonrpc":"2.0","method":"addOne","params":{"n":10},"id":2}]`))
	require.NoError(t, err)
	resps, err := jsonrpc.DecodeResponses(reply)
	require.NoError(t, err)
	require.Len(t, resps, 2)
	assert.JSONEq(t, "2", string(resps[0].Result()))
	assert.JSONEq(t, "11", string(resps[1].Result()))
}

// Handler takes any MessageHandler, so message-level middleware can wrap a
// Server before it is mounted.
func TestHandlerServesWrappedMessageHandler(t *testing.T) {
	s := newServer(t)
	var seen, replied []string
	logged := jsonrpc.MessageHandlerFunc(func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
		seen = append(seen, string(msg))
		out, err := s.HandleMessage(ctx, msg)
		replied = append(replied, string(out))
		return out, err
	})
	ts := httptest.NewServer(&jsonrpchttp.Handler{Server: logged})
	defer ts.Close()
	client := jsonrpc.NewClient(&jsonrpchttp.Sender{URL: ts.URL})

	var result int
	require.NoError(t, client.Call(context.Background(), "addOne", addOneParams{N: 1}, &result))
	assert.Equal(t, 2, result)
	assert.Equal(t, []string{`{"jsonrpc":"2.0","method":"addOne","params":{"n":1},"id":1}`}, seen)
	require.Len(t, replied, 1)
	assert.JSONEq(t, `{"jsonrpc":"2.0","result":2,"id":1}`, replied[0])
}

// A MessageHandler error is an HTTP 500, and nothing to send is a 204.
func TestHandlerWithFakeMessageHandler(t *testing.T) {
	serve := func(reply string, err error) *http.Response {
		h := &jsonrpchttp.Handler{Server: jsonrpc.MessageHandlerFunc(
			func(context.Context, jsontext.Value) (jsontext.Value, error) {
				if reply == "" {
					return nil, err
				}
				return jsontext.Value(reply), err
			})}
		ts := httptest.NewServer(h)
		t.Cleanup(ts.Close)
		resp, postErr := http.Post(ts.URL, "application/json", strings.NewReader(`{}`))
		require.NoError(t, postErr)
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	assert.Equal(t, http.StatusInternalServerError, serve("", errors.New("boom")).StatusCode)
	assert.Equal(t, http.StatusNoContent, serve("", nil).StatusCode)

	resp := serve(`{"jsonrpc":"2.0","result":true,"id":1}`, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"jsonrpc":"2.0","result":true,"id":1}`, string(body))
}

func TestClientSendBatchOverHTTP(t *testing.T) {
	_, client := newTestHTTP(t)

	params := func(n int) jsonrpc.Params {
		p, err := jsonrpc.NewParams(addOneParams{N: n})
		require.NoError(t, err)
		return p
	}
	var b jsonrpc.RequestBatch
	b.AddRequest(jsonrpc.NewRequest("addOne", params(1), jsonrpc.IntID(1)))
	b.AddRequest(jsonrpc.NewRequest("addOne", params(10), jsonrpc.IntID(2)))

	rb, err := client.SendBatch(context.Background(), b...)
	require.NoError(t, err)
	var one, two int
	require.NoError(t, rb.DecodeResult(jsonrpc.IntID(1), &one))
	require.NoError(t, rb.DecodeResult(jsonrpc.IntID(2), &two))
	assert.Equal(t, 2, one)
	assert.Equal(t, 11, two)

	// Only notifications: the handler answers 204 and there is nothing to read.
	rb, err = client.SendBatch(context.Background(),
		jsonrpc.NewNotification("addOne", params(1)),
		jsonrpc.NewNotification("addOne", params(2)))
	require.NoError(t, err)
	assert.Nil(t, rb)
}
