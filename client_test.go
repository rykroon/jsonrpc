package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClientSend(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	req := NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1))
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	require.False(t, resp.isError())

	var got addResult
	require.NoError(t, resp.DecodeResult(&got))
	require.Equal(t, addResult{Sum: 5}, got)
}

func TestClientSendRPCError(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	req := NewRequest("fail", mustParams(t, struct{}{}), IntID(1))
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.isError())
	require.Equal(t, -32001, resp.error.Code())
	require.Equal(t, "custom", resp.error.Message())
	require.JSONEq(t, `{"x":1}`, string(resp.error.Data()))
}

func TestClientSendInternalError(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	req := NewRequest("boom", mustParams(t, struct{}{}), IntID(1))
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.isError())
	require.Equal(t, CodeInternalError, resp.error.Code())
}

func TestClientSendNotification(t *testing.T) {
	s := NewServer()
	called := make(chan struct{}, 1)
	s.Register("ping", func(_ context.Context, _ struct{}) (struct{}, error) {
		called <- struct{}{}
		return struct{}{}, nil
	})
	c := NewClient(s.Sender())

	resp, err := c.Send(context.Background(), NewNotification("ping", Params{}))
	require.NoError(t, err)
	require.True(t, resp.IsZero())
	<-called
}

func TestClientCall(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	var got addResult
	err := c.Call(context.Background(), "add", addParams{A: 2, B: 3}, &got)
	require.NoError(t, err)
	require.Equal(t, addResult{Sum: 5}, got)

	// A nil result target skips decoding.
	err = c.Call(context.Background(), "add", addParams{A: 1, B: 1}, nil)
	require.NoError(t, err)
}

func TestClientCallServerError(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	err := c.Call(context.Background(), "fail", struct{}{}, nil)
	require.Error(t, err)

	rpcErr, ok := FromError(err)
	require.True(t, ok)
	require.Equal(t, -32001, rpcErr.Code())
	require.Equal(t, "custom", rpcErr.Message())

	var detail map[string]int
	require.NoError(t, rpcErr.DecodeData(&detail))
	require.Equal(t, 1, detail["x"])
}

func TestClientCallGeneratesUniqueIDs(t *testing.T) {
	s := newTestServer(t)
	var ids []string
	c := NewClient(spySender(t, s, func(req Request) {
		ids = append(ids, req.ID().String())
	}))

	err := c.Call(context.Background(), "add", addParams{}, nil)
	require.NoError(t, err)
	err = c.Call(context.Background(), "add", addParams{}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"1", "2"}, ids)
}

func TestClientSetIDGenerator(t *testing.T) {
	s := newTestServer(t)
	var sent []ID
	c := NewClient(spySender(t, s, func(req Request) {
		sent = append(sent, req.ID())
	}))
	n := 0
	c.SetIDGenerator(func() ID {
		n++
		return StringID("req-" + strconv.Itoa(n))
	})

	require.NoError(t, c.Call(context.Background(), "add", addParams{}, nil))
	require.NoError(t, c.Call(context.Background(), "add", addParams{}, nil))
	require.Equal(t, []ID{StringID("req-1"), StringID("req-2")}, sent)

	// Notify sends no id, so it leaves the generator alone.
	require.NoError(t, c.Notify(context.Background(), "add", nil))
	require.Equal(t, 2, n)
}

func TestClientSetIDGeneratorNilRestoresCounter(t *testing.T) {
	s := newTestServer(t)
	var sent ID
	c := NewClient(spySender(t, s, func(req Request) {
		sent = req.ID()
	}))
	c.SetIDGenerator(func() ID { return StringID("x") })
	c.SetIDGenerator(nil)
	require.NoError(t, c.Call(context.Background(), "add", addParams{}, nil))
	require.Equal(t, IntID(1), sent)
}

func TestClientSetIDGeneratorRejectsInvalidIDs(t *testing.T) {
	decoded := func(raw string) ID {
		var id ID
		require.NoError(t, json.Unmarshal([]byte(raw), &id))
		return id
	}
	for name, tc := range map[string]struct {
		id   ID
		want string
	}{
		"zero":       {ID{}, "zero ID"},
		"null":       {decoded(`null`), "returned null"},
		"fractional": {decoded(`1.5`), "returned 1.5"},
		"exponent":   {decoded(`1e3`), "returned 1e3"},
	} {
		t.Run(name, func(t *testing.T) {
			sent := 0
			c := NewClient(rawSender("", &sent))
			c.SetIDGenerator(func() ID { return tc.id })
			err := c.Call(context.Background(), "add", nil, nil)
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, sent)
		})
	}

	// Negative integers are fine.
	s := newTestServer(t)
	var sent ID
	c := NewClient(spySender(t, s, func(req Request) {
		sent = req.ID()
	}))
	c.SetIDGenerator(func() ID { return IntID(-7) })
	require.NoError(t, c.Call(context.Background(), "add", addParams{}, nil))
	require.Equal(t, IntID(-7), sent)
}

func TestClientSetIDGeneratorAfterUsePanics(t *testing.T) {
	c := NewClient(newTestServer(t).Sender())
	err := c.Call(context.Background(), "add", addParams{}, nil)
	require.NoError(t, err)
	require.Panics(t, func() { c.SetIDGenerator(func() ID { return IntID(1) }) })
}

func TestClientNotify(t *testing.T) {
	s := NewServer()
	called := make(chan struct{}, 1)
	s.Register("ping", func(_ context.Context, _ struct{}) (struct{}, error) {
		called <- struct{}{}
		return struct{}{}, nil
	})
	c := NewClient(s.Sender())

	require.NoError(t, c.Notify(context.Background(), "ping", nil))
	<-called
}

// A transport that hands back no response to a call breaks the protocol.
func TestClientCallRejectsNoResponse(t *testing.T) {
	c := NewClient(rawSender("", nil))
	err := c.Call(context.Background(), "add", nil, nil)
	require.ErrorIs(t, err, ErrInvalidResponse)
	require.ErrorContains(t, err, `no response for call "add"`)
}

// Call must not decode another request's response as its own.
func TestClientCallChecksResponseID(t *testing.T) {
	respond := func(resp Response) *Client {
		return NewClient(replySender(t, resp))
	}

	t.Run("a mismatched success is rejected undecoded", func(t *testing.T) {
		got := addResult{Sum: -1}
		err := respond(NewSuccessResponse(jsontext.Value(`{"sum":5}`), IntID(99))).
			Call(context.Background(), "add", nil, &got)
		require.ErrorIs(t, err, ErrInvalidResponse)
		require.ErrorContains(t, err, "id 99 does not match request id 1")
		require.Equal(t, addResult{Sum: -1}, got)
	})

	t.Run("a mismatched error is not reported as the server's", func(t *testing.T) {
		err := respond(NewErrorResponse(NewError(CodeInternalError, "theirs"), StringID("1"))).
			Call(context.Background(), "add", nil, nil)
		require.ErrorIs(t, err, ErrInvalidResponse)
		require.ErrorContains(t, err, `id "1" does not match request id 1`)
		_, isRPC := FromError(err)
		require.False(t, isRPC)
	})

	t.Run("a null id is accepted on an error", func(t *testing.T) {
		err := respond(NewErrorResponse(NewError(CodeParseError, "bad"), ID{})).
			Call(context.Background(), "add", nil, nil)
		e, ok := FromError(err)
		require.True(t, ok)
		require.Equal(t, CodeParseError, e.Code())
	})

	t.Run("but not on a success", func(t *testing.T) {
		err := respond(NewSuccessResponse(jsontext.Value(`1`), ID{})).
			Call(context.Background(), "add", nil, nil)
		require.ErrorIs(t, err, ErrInvalidResponse)
		require.ErrorContains(t, err, "id null does not match")
	})
}

func TestSendPropagatesCallerID(t *testing.T) {
	s := newTestServer(t)
	var seen ID
	c := NewClient(spySender(t, s, func(req Request) {
		seen = req.ID()
	}))

	req := NewRequest("add", mustParams(t, addParams{A: 1, B: 2}), StringID("req-abc"))
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	require.False(t, resp.isError())
	require.Equal(t, StringID("req-abc"), seen)
	require.JSONEq(t, `"req-abc"`, resp.id.String())
}

func TestClientSetOptions(t *testing.T) {
	// tempOptions is the wire form both sides must agree on: "21.5C", not 21.5.
	tempOptions := json.JoinOptions(
		json.WithUnmarshalers(tempUnmarshaler(nil)),
		json.WithMarshalers(tempMarshaler),
	)
	newServer := func() *Server {
		s := NewServer()
		s.SetOptions(tempOptions)
		s.Register("echo", echoTemp)
		return s
	}

	t.Run("a client without the options cannot reach the server", func(t *testing.T) {
		c := NewClient(newServer().Sender())
		var got tempResult
		err := c.Call(context.Background(), "echo", tempParams{T: 21.5}, &got)
		// The client marshals a bare number; the server's unmarshaler wants a string.
		e, ok := FromError(err)
		require.True(t, ok)
		require.Equal(t, CodeInvalidParams, e.Code())
	})

	t.Run("matching options round-trip params and result", func(t *testing.T) {
		c := NewClient(newServer().Sender())
		c.SetOptions(tempOptions)

		var got tempResult
		err := c.Call(context.Background(), "echo", tempParams{T: 21.5}, &got)
		require.NoError(t, err)
		require.Equal(t, temperature(21.5), got.T)
	})

	t.Run("the options reach the params Notify marshals", func(t *testing.T) {
		var seen Params
		s := NewServer()
		s.RegisterRaw("note", func(_ context.Context, req Request) (jsontext.Value, error) {
			seen = req.Params()
			return nil, nil
		})
		c := NewClient(s.Sender())
		c.SetOptions(tempOptions)

		require.NoError(t, c.Notify(context.Background(), "note", tempParams{T: 21.5}))
		require.JSONEq(t, `{"t":"21.5C"}`, seen.String())
	})
}

func TestClientSetOptionsPanicsAfterUse(t *testing.T) {
	tempOptions := json.WithMarshalers(tempMarshaler)
	newIdleClient := func() *Client {
		s := NewServer()
		s.Register("echo", echoTemp)
		return NewClient(s.Sender())
	}

	t.Run("after Call", func(t *testing.T) {
		c := newIdleClient()
		err := c.Call(context.Background(), "echo", tempParams{}, nil)
		require.NoError(t, err)
		require.Panics(t, func() { c.SetOptions(tempOptions) })
	})

	t.Run("after Notify", func(t *testing.T) {
		c := newIdleClient()
		require.NoError(t, c.Notify(context.Background(), "echo", tempParams{}))
		require.Panics(t, func() { c.SetOptions(tempOptions) })
	})

	t.Run("Send applies no options, so it leaves them open", func(t *testing.T) {
		c := newIdleClient()
		_, err := c.Send(context.Background(), NewRequest("echo", Params{}, IntID(1)))
		require.NoError(t, err)
		require.NotPanics(t, func() { c.SetOptions(tempOptions) })
	})
}

func TestClientRefusesEmptyMethod(t *testing.T) {
	sent := 0
	c := NewClient(rawSender("", &sent))
	require.Error(t, c.Call(context.Background(), "", nil, nil))
	require.Error(t, c.Notify(context.Background(), "", nil))
	require.Zero(t, sent)
}

// The Client encodes the envelope; the Sender sees only bytes.
func TestClientEncodesEnvelope(t *testing.T) {
	var msgs []string
	c := NewClient(SenderFunc(func(_ context.Context, msg jsontext.Value) (jsontext.Value, error) {
		msgs = append(msgs, string(msg))
		return jsontext.Value(`{"jsonrpc":"2.0","result":null,"id":1}`), nil
	}))

	require.NoError(t, c.Call(context.Background(), "add", addParams{A: 1, B: 2}, nil))
	require.NoError(t, c.Notify(context.Background(), "ping", nil))
	require.Equal(t, []string{
		`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1}`,
		`{"jsonrpc":"2.0","method":"ping"}`,
	}, msgs)
}

// The spec forbids replying to a notification; a reply anyway is ignored.
func TestClientIgnoresReplyToNotification(t *testing.T) {
	c := NewClient(rawSender(`<html>not json</html>`, nil))
	require.NoError(t, c.Notify(context.Background(), "ping", nil))

	resp, err := c.Send(context.Background(), NewNotification("ping", Params{}))
	require.NoError(t, err)
	require.True(t, resp.IsZero())
}

func TestClientSendEmptyReplyIsZero(t *testing.T) {
	c := NewClient(rawSender("", nil))
	resp, err := c.Send(context.Background(), NewRequest("add", Params{}, IntID(1)))
	require.NoError(t, err)
	require.True(t, resp.IsZero())
}

// A reply that is not JSON stays a syntax error; valid JSON that is not one
// response wraps ErrInvalidResponse.
func TestClientClassifiesBadReplies(t *testing.T) {
	err := NewClient(rawSender(`{"jsonrpc":`, nil)).Call(context.Background(), "add", nil, nil)
	require.NotErrorIs(t, err, ErrInvalidResponse)
	_, isSyntax := errors.AsType[*jsontext.SyntacticError](err)
	require.True(t, isSyntax, "%v", err)

	for _, reply := range []string{
		`[{"jsonrpc":"2.0","result":1,"id":1}]`,
		`"hello"`,
		`{"jsonrpc":"2.0","id":1}`,
	} {
		err := NewClient(rawSender(reply, nil)).Call(context.Background(), "add", nil, nil)
		require.ErrorIs(t, err, ErrInvalidResponse, "reply %s", reply)
	}
}

func TestClientSendPassesThroughSenderError(t *testing.T) {
	boom := errors.New("connection reset")
	c := NewClient(SenderFunc(func(context.Context, jsontext.Value) (jsontext.Value, error) {
		return nil, boom
	}))
	_, err := c.Send(context.Background(), NewRequest("add", Params{}, IntID(1)))
	require.Same(t, boom, err)
	require.Same(t, boom, c.Call(context.Background(), "add", nil, nil))
	require.Same(t, boom, c.Notify(context.Background(), "add", nil))
}
