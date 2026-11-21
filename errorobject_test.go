package jsonrpc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestErrIsMatchesCode(t *testing.T) {
	errNotFound := NewError(-32004, "not found").Err()

	require.ErrorIs(t, withData(NewError(-32004, "user 7 not found"), []int{7}).Err(), errNotFound)
	require.ErrorIs(t, fmt.Errorf("lookup: %w", errNotFound), errNotFound)
	require.NotErrorIs(t, NewError(-32005, "not found").Err(), errNotFound)
	require.NotErrorIs(t, errors.New("not found"), errNotFound)

	// A server error still matches after crossing the wire.
	s := NewServer()
	s.Register("find", func(context.Context, struct{}) (any, error) {
		return nil, errNotFound
	})
	err := NewClient(s.Sender()).Call(context.Background(), "find", struct{}{}, nil)
	require.ErrorIs(t, err, errNotFound)
}

func TestFromError(t *testing.T) {
	e := withData(NewError(-32004, "not found"), []int{7})

	got, ok := FromError(e.Err())
	require.True(t, ok)
	require.Equal(t, e, got, "Err round-trips through FromError unchanged")

	got, ok = FromError(fmt.Errorf("lookup: %w", e.Err()))
	require.True(t, ok, "FromError looks through %%w wrapping")
	require.Equal(t, e, got)

	_, ok = FromError(nil)
	require.False(t, ok)
	_, ok = FromError(errors.New("x"))
	require.False(t, ok)

	require.Equal(t, "jsonrpc: -32004 not found", e.Err().Error())
}

// Decoding copies the data, so reusing the input buffer leaves it intact.
func TestErrorDecodedDataDoesNotAlias(t *testing.T) {
	in := []byte(`{"code":1,"message":"x","data":[1]}`)
	var e Error
	require.NoError(t, json.Unmarshal(in, &e))
	for i := range in {
		in[i] = ' '
	}
	require.Equal(t, `[1]`, string(e.Data()))
}

func TestErrorDataAbsent(t *testing.T) {
	require.Nil(t, NewError(1, "x").Data())
}

func TestErrorWithData(t *testing.T) {
	base := NewError(-32001, "custom")
	e, err := base.WithData(map[string]int{"x": 1})
	require.NoError(t, err)
	require.JSONEq(t, `{"x":1}`, string(e.Data()))
	require.Equal(t, base.Code(), e.Code())
	require.Equal(t, base.Message(), e.Message())

	// The receiver is never modified, so shared errors are safe.
	require.Empty(t, base.Data())

	// A failed marshal returns the receiver unchanged alongside the error.
	got, err := e.WithData(make(chan int))
	require.Error(t, err)
	require.JSONEq(t, `{"x":1}`, string(e.Data()))
	require.JSONEq(t, `{"x":1}`, string(got.Data()))

	got, err = base.WithData(make(chan int))
	require.Error(t, err)
	require.Equal(t, base.Code(), got.Code())
	require.Equal(t, base.Message(), got.Message())
	require.Nil(t, got.Data())
}

func TestErrorWithDataOptions(t *testing.T) {
	e, err := NewError(-32001, "custom").WithData(
		map[string][]int{"x": nil},
		json.FormatNilSliceAsNull(true),
	)
	require.NoError(t, err)
	require.JSONEq(t, `{"x":null}`, string(e.Data()))
}

// withData is WithData for test data known to be marshalable.
func withData(e Error, data any) Error {
	c, err := e.WithData(data)
	if err != nil {
		panic(err)
	}
	return c
}

// TestErrorDataUsesJSONV2 pins the escaping: v1 would write \u003c here.
func TestErrorDataUsesJSONV2(t *testing.T) {
	e := withData(NewError(CodeServerError, "x"), map[string]string{"q": "<b>&</b>"})
	require.Equal(t, `{"q":"<b>&</b>"}`, string(e.Data()))

	var out map[string]string
	require.NoError(t, e.DecodeData(&out))
	require.Equal(t, "<b>&</b>", out["q"])
}

func TestErrorJSONRoundTrip(t *testing.T) {
	e := withData(NewError(CodeInvalidParams, "bad"), map[string]int{"x": 1})
	b, err := json.Marshal(e)
	require.NoError(t, err)
	require.JSONEq(t, `{"code":-32602,"message":"bad","data":{"x":1}}`, string(b))

	var got Error
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, e.Code(), got.Code())
	require.Equal(t, e.Message(), got.Message())
	require.JSONEq(t, `{"x":1}`, string(got.Data()))

	b, err = json.Marshal(NewError(CodeInvalidParams, "bad"))
	require.NoError(t, err)
	require.Equal(t, `{"code":-32602,"message":"bad"}`, string(b), "absent data is omitted")
}

func TestErrorUnmarshalRejectsMalformed(t *testing.T) {
	for _, in := range []string{
		`null`,
		`[]`,
		`{"code":1.5,"message":"x"}`,
		`{"code":"1","message":"x"}`,
		`{"code":1,"message":2}`,
		`{"code":null,"message":"x"}`,
		`{"code":1,"message":null}`,
		`{"code":true,"message":"x"}`,
		`{"code":1,"code":2,"message":"x"}`,
	} {
		e := withData(NewError(1, "keep"), 1)
		require.Error(t, json.Unmarshal([]byte(in), &e), in)
		require.Zero(t, e.Code(), "a failed decode leaves the receiver zeroed: %s", in)
	}

	var e Error
	require.NoError(t, json.Unmarshal([]byte(`{"code":1,"message":"x","extra":true}`), &e))
	require.Equal(t, NewError(1, "x"), e, "undefined members are skipped")
}

// Data hands out a copy, so a caller cannot alter the bytes an Error holds.
func TestErrorDataDoesNotAlias(t *testing.T) {
	e := withData(NewError(CodeServerError, "x"), []int{1})
	e.Data()[0] = 'x'
	require.Equal(t, `[1]`, string(e.Data()))
}

func TestErrorsMatchByCode(t *testing.T) {
	s := NewServer()
	c := NewClient(s.Sender())
	err := c.Call(context.Background(), "missing", nil, nil)
	e, ok := FromError(err)
	require.True(t, ok)
	require.Equal(t, CodeMethodNotFound, e.Code())
	require.ErrorIs(t, err, NewError(CodeMethodNotFound, "other message").Err())
	require.NotErrorIs(t, err, NewError(CodeInvalidParams, e.Message()).Err())
}

func TestErrorDecodeRequiresCodeAndMessage(t *testing.T) {
	for _, in := range []string{`{}`, `{"code":1}`, `{"message":"m"}`} {
		var e Error
		require.Error(t, json.Unmarshal([]byte(in), &e), in)
	}
	var e Error
	require.NoError(t, json.Unmarshal([]byte(`{"code":1,"message":""}`), &e))

	var resp Response
	require.Error(t, json.Unmarshal([]byte(`{"jsonrpc":"2.0","error":{},"id":1}`), &resp))
}
