package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestBatchAddRequest(t *testing.T) {
	var b RequestBatch
	b.AddRequest(NewRequest("add", mustParams(t, addParams{A: 1, B: 2}), IntID(1)))
	b.AddRequest(NewNotification("ping", Params{}))
	require.Len(t, b, 2)

	var msg string
	c := NewClient(SenderFunc(func(_ context.Context, m jsontext.Value) (jsontext.Value, error) {
		msg = string(m)
		return jsontext.Value(`[{"jsonrpc":"2.0","result":{"sum":3},"id":1}]`), nil
	}))
	_, err := c.SendBatch(context.Background(), b...)
	require.NoError(t, err)
	require.Equal(t,
		`[{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},{"jsonrpc":"2.0","method":"ping"}]`,
		msg)
}

func TestClientSendBatch(t *testing.T) {
	s := newTestServer(t)
	called := make(chan struct{}, 1)
	s.Register("ping", func(_ context.Context, _ struct{}) (struct{}, error) {
		called <- struct{}{}
		return struct{}{}, nil
	})
	c := NewClient(s.Sender())

	rb, err := c.SendBatch(context.Background(),
		NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)),
		NewNotification("ping", Params{}),
		NewRequest("fail", mustParams(t, struct{}{}), StringID("f")),
	)
	require.NoError(t, err)
	<-called
	require.Len(t, rb, 2)

	resp, ok := rb.Get(IntID(1))
	require.True(t, ok)
	require.JSONEq(t, `{"sum":5}`, string(resp.Result()))

	var got addResult
	require.NoError(t, rb.DecodeResult(IntID(1), &got))
	require.Equal(t, addResult{Sum: 5}, got)

	_, ok = rb.Get(StringID("f"))
	require.True(t, ok)
	e, ok := FromError(rb.DecodeResult(StringID("f"), nil))
	require.True(t, ok)
	require.Equal(t, -32001, e.Code())

	// Ids are typed: the string "1" is not the number 1.
	_, ok = rb.Get(StringID("1"))
	require.False(t, ok)
}

func TestClientSendBatchConcurrentServer(t *testing.T) {
	s := NewServer()
	s.SetBatchMode(BatchConcurrent)
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	c := NewClient(s.Sender())

	var b RequestBatch
	for i := range 20 {
		b.AddRequest(NewRequest("add", mustParams(t, addParams{A: i, B: i}), IntID(i+1)))
	}
	rb, err := c.SendBatch(context.Background(), b...)
	require.NoError(t, err)
	for i := range 20 {
		var got addResult
		require.NoError(t, rb.DecodeResult(IntID(i+1), &got))
		require.Equal(t, 2*i, got.Sum)
	}
}

func TestClientSendBatchRefusesBeforeSending(t *testing.T) {
	sent := 0
	c := NewClient(rawSender(`[]`, &sent))

	_, err := c.SendBatch(context.Background())
	require.ErrorContains(t, err, "batch must not be empty")

	_, err = c.SendBatch(context.Background(),
		NewRequest("add", Params{}, IntID(1)),
		NewRequest("add", Params{}, IntID(1)),
	)
	require.ErrorContains(t, err, "duplicate id 1")
	require.Zero(t, sent)

	// Notifications have no id to collide.
	_, err = c.SendBatch(context.Background(), NewNotification("a", Params{}), NewNotification("a", Params{}))
	require.NoError(t, err)
	require.Equal(t, 1, sent)
}

// The spec forbids replying to a batch of only notifications; a reply anyway
// is ignored.
func TestClientSendBatchAllNotifications(t *testing.T) {
	c := NewClient(rawSender(`<html>not json</html>`, nil))
	rb, err := c.SendBatch(context.Background(), NewNotification("ping", Params{}))
	require.NoError(t, err)
	require.Nil(t, rb)
}

// A batch rejected as a whole is answered with one error response.
func TestClientSendBatchRejectedAsWhole(t *testing.T) {
	s := NewServer()
	s.SetMaxBatchSize(1)
	c := NewClient(s.Sender())

	_, err := c.SendBatch(context.Background(),
		NewRequest("add", Params{}, IntID(1)),
		NewRequest("add", Params{}, IntID(2)),
	)
	e, ok := FromError(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, CodeInvalidRequest, e.Code())

	// Leading whitespace does not hide that the reply is one object.
	c = NewClient(rawSender(" \n"+`{"jsonrpc":"2.0","error":{"code":-32600,"message":"no"},"id":null}`, nil))
	_, err = c.SendBatch(context.Background(), NewRequest("add", Params{}, IntID(1)))
	e, ok = FromError(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, CodeInvalidRequest, e.Code())
}

func TestClientSendBatchBadReplies(t *testing.T) {
	send := func(reply string) error {
		_, err := NewClient(rawSender(reply, nil)).
			SendBatch(context.Background(), NewRequest("add", Params{}, IntID(1)))
		return err
	}

	err := send(`{"jsonrpc":"2.0","result":1,"id":1}`)
	require.ErrorIs(t, err, ErrInvalidResponse)
	require.ErrorContains(t, err, "single response to a batch")

	err = send(`[{"jsonrpc":`)
	require.NotErrorIs(t, err, ErrInvalidResponse)
	_, isSyntax := errors.AsType[*jsontext.SyntacticError](err)
	require.True(t, isSyntax, "%v", err)

	require.ErrorIs(t, send(`[{"jsonrpc":"2.0","id":1}]`), ErrInvalidResponse)
	require.ErrorIs(t, send(`"hello"`), ErrInvalidResponse)
}

func TestClientSendBatchMissingResponses(t *testing.T) {
	c := NewClient(rawSender("", nil))
	rb, err := c.SendBatch(context.Background(), NewRequest("add", Params{}, IntID(1)))
	require.NoError(t, err)
	require.Nil(t, rb)

	err = rb.DecodeResult(IntID(1), nil)
	require.ErrorIs(t, err, ErrInvalidResponse)
	require.ErrorContains(t, err, "no response for id 1")
}

func TestResponseBatchGet(t *testing.T) {
	rb := ResponseBatch{
		NewSuccessResponse(jsontext.Value(`1`), IntID(1)),
		NewErrorResponse(NewError(CodeParseError, "bad element"), ID{}), // null id
	}

	// Neither a zero id nor any client id finds the null-id error.
	_, ok := rb.Get(ID{})
	require.False(t, ok)
	_, ok = rb.Get(IntID(2))
	require.False(t, ok)

	resp, ok := rb.Get(IntID(1))
	require.True(t, ok)
	require.JSONEq(t, `1`, string(resp.Result()))
}

func TestClientSendBatchPassesThroughSenderError(t *testing.T) {
	boom := errors.New("connection reset")
	c := NewClient(SenderFunc(func(context.Context, jsontext.Value) (jsontext.Value, error) {
		return nil, boom
	}))
	_, err := c.SendBatch(context.Background(), NewRequest("add", Params{}, IntID(1)))
	require.Same(t, boom, err)
}
