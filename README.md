# jsonrpc

A small, transport-agnostic JSON-RPC 2.0 toolkit for Go.

```
go get github.com/rykroon/jsonrpc
```

Requires Go 1.27 or later: the package uses `encoding/json/v2` and generic
methods.

## Quick start

```go
package main

import (
    "context"
    "fmt"

    "github.com/rykroon/jsonrpc"
)

type AddParams struct {
    A int `json:"a"`
    B int `json:"b"`
}

func main() {
    s := jsonrpc.NewServer()
    s.Register("add", func(_ context.Context, p AddParams) (int, error) {
        return p.A + p.B, nil
    })

    c := jsonrpc.NewClient(s.Sender())

    var sum int
    if err := c.Call(context.Background(), "add", AddParams{A: 2, B: 3}, &sum); err != nil {
        panic(err)
    }
    fmt.Println(sum) // 5
}
```

## Middleware

Cross-cutting concerns — auth, logging, validation — are written once as
`Middleware` (`func(RequestHandler) RequestHandler`) and composed with
handlers. A `RequestHandler` is `func(ctx, Request) (Response, error)`.
Middleware sees the `Request` with its `Params` still undecoded, so it layers cleanly over typed handlers without touching the typed pipeline:

```go
// logging knows nothing about any handler's param or result types.
func logging(next jsonrpc.RequestHandler) jsonrpc.RequestHandler {
    return func(ctx context.Context, req jsonrpc.Request) (jsonrpc.Response, error) {
        log.Printf("rpc %s params: %s", req.Method(), req.Params())
        resp, err := next(ctx, req)
        if err != nil {
            return jsonrpc.Response{}, fmt.Errorf("rpc: %w", err) // wrapping survives to the ErrorHandler
        }
        return resp, nil
    }
}

s := jsonrpc.NewServer()
s.Use(logging) // server-wide: applied to every request

// or per method (mw[0] is outermost), wrapped inside any server-wide middleware:
s.Register("add", add, requireAuth)
```

`Use` must be called before registering methods. The first middleware listed
is the outermost layer, and server-wide middleware wraps around per-method
middleware. Server-wide middleware also wraps the method lookup, so it sees
calls to unknown methods and can reroute a call by changing its method.

To replace a result, return `NewSuccessResponse(result, req.ID())`. The reply
always keeps the id the client sent. Report failures as an `error`; an error
`Response` returned with a nil error skips the `ErrorHandler`.

## Encoding and decoding

Params are decoded into `P` and results marshaled from `R` with
`encoding/json/v2`. `Server.SetOptions` installs json/v2 options for every
method, so a type can take a wire form it does not define itself:

```go
s := jsonrpc.NewServer()
s.SetOptions(json.WithMarshalers(
    json.MarshalToFunc(func(e *jsontext.Encoder, t time.Time) error {
        return e.WriteToken(jsontext.Int(t.Unix())) // time.Time results as Unix seconds
    }),
))
s.Register("epoch", epoch) // any time.Time in epoch's result uses the marshaler
```

`SetOptions` must be called before registering methods. To give one method
its own options, adapt it yourself:
`s.RegisterRequestHandler("m", jsonrpc.NewRequestHandler(fn, opts))`.
The options cover the payload only; the JSON-RPC envelope always uses the
package's own encoding. Error data takes options at construction:
`NewError(code, msg).WithData(v, opts)`.

`Client.SetOptions` is the mirror on the other side of the wire, covering the
params `Call` and `Notify` marshal and the result `Call` decodes, so a client
can speak the wire form its server installed:

```go
c := jsonrpc.NewClient(sender)
c.SetOptions(json.WithUnmarshalers(/* the marshaler's inverse */))

var at time.Time
c.Call(ctx, "epoch", nil, &at) // decodes the Unix seconds the server sent
```

It must be called before the first `Call` or `Notify`. `Client.Send` is
outside it — the `Request` is already built, and the envelope's form is fixed
by the spec, so the client encodes it its own way and ignores the options.

## Errors

Everything that can fail returns a plain `error`. A handler's error passes
through middleware and `Server.ServeRequest` unconverted; `Server.ServeMessage` then
gives it to the server's `ErrorHandler`, which decides what the client sees.
A message that never decodes into a `Request` (malformed JSON, an invalid
request object, an empty or oversized batch) skips the `ErrorHandler`; the
server answers it with a Parse error or Invalid Request itself.

`jsonrpc.Error` is the error object as plain data — an immutable value,
compared by `Code()` rather than `==` — and does not implement `error`, much
like gRPC's `status.Status`.
`Err()` wraps it as one, and `jsonrpc.FromError` gets it back, looking through
`%w` wrapping. Returning an `Error`'s `Err()` says you classified the failure
yourself; anything else leaves that to the `ErrorHandler`:

```go
func getUser(ctx context.Context, p GetUserParams) (User, error) {
    u, ok := users[p.ID]
    if !ok {
        // On a marshal failure WithData returns the error without data.
        e, _ := jsonrpc.NewError(-32004, "user not found").WithData(p.ID)
        return User{}, e.Err()
    }
    return u, nil
}

s.SetErrorHandler(func(ctx context.Context, req jsonrpc.Request, err error) jsonrpc.Error {
    // First: params that did not decode. The cause is pe.Err, usually a
    // *json.SemanticError.
    if pe, ok := errors.AsType[*jsonrpc.ParamsError](err); ok {
        return jsonrpc.NewError(jsonrpc.CodeInvalidParams, pe.Err.Error())
    }
    if e, ok := jsonrpc.FromError(err); ok {
        return e // already client-safe
    }
    log.Printf("rpc %s: %v", req.Method(), err) // keep the detail off the wire
    return jsonrpc.NewError(jsonrpc.CodeInternalError, "internal error")
})
```

The default sends a `*ParamsError` as Invalid params, a carried `Error`
through untouched, and anything else as an Internal error carrying the error's
message.

The spec's predefined error codes are the constants `CodeParseError`,
`CodeInvalidRequest`, `CodeMethodNotFound`, `CodeInvalidParams`, and
`CodeInternalError`. A caller tests what came back from `Client.Call` with
`FromError` and `Code`:

```go
err := c.Call(ctx, "add", params, &sum)
if e, ok := jsonrpc.FromError(err); ok && e.Code() == jsonrpc.CodeMethodNotFound {
    // the server has no such method
}
```

Errors made by `Err()` also match each other by code under `errors.Is`, so an
application error declared once — `var errNotFound = jsonrpc.NewError(-32004,
"not found")` — is recognized with `errors.Is(err, errNotFound.Err())`.

## What it gives you

- `Server` — a method registry. `Register` installs a `Handler`
  (`func(ctx, P) (R, error)`), the normal way to write a method;
  for raw JSON, `P` can be `Params` and `R` `jsontext.Value`.
  `RegisterRequestHandler` installs a `RequestHandler`, which receives the
  whole `Request` and returns the `Response`.
- `Middleware` / `Server.Use` — compose auth, logging, and validation
  around handlers (per-method or server-wide).
- `Client.Call` / `Client.Notify` — one-line method calls with params
  marshaling, id generation, and result decoding; a server error comes back
  as an `error` that `FromError` turns into an `Error`, and a reply that is
  valid JSON but not a valid response wraps `ErrInvalidResponse`.
  `Client.SetIDGenerator` replaces the default counter with your own id
  scheme. `Client.Send` is the
  low-level escape hatch: it encodes a `Request`, sends it through the
  `Sender`, and decodes the reply. A `Sender` only moves bytes —
  `Send(ctx, msg) (reply, err)`, the same shape as `Server.ServeMessage` — so
  a transport (in-process, HTTP, WebSocket, etc.) never encodes or checks
  the envelope itself.
- `Client.SendBatch` / `RequestBatch` / `ResponseBatch` — send several
  requests in one message. Collect them with `RequestBatch.AddRequest` and
  pass `c.SendBatch(ctx, b...)`; look the replies up with
  `ResponseBatch.Get(id)`, or `DecodeResult(id, &out)` to decode one the way
  `Call` does. A batch the server rejects as a whole comes back as an error
  `FromError` understands.
- `Server.SetErrorHandler` — one place to decide what every failed request
  looks like on the wire: sanitize messages, remap codes, attach `Data`, log the
  cause. Also called for notification failures, which send no reply.
- `Server.SetOptions` — install json/v2 options (e.g. `json.WithMarshalers`,
  `json.WithUnmarshalers`) that control how every method's params are
  decoded and results encoded. They never reach the envelope, whose wire
  form the spec fixes. `Client.SetOptions` installs the same policy on the
  calling side.
- `Server.SetMaxBatchSize` — cap the elements in one batch. A larger batch
  is answered with a single Invalid Request error and no handler runs.
  Defaults to `DefaultMaxBatchSize` (100); `SetMaxBatchSize(0)` removes the
  limit.
- `Server.SetBatchMode` — `BatchSequential` (default) serves a batch one
  element at a time; `BatchConcurrent` serves every element in its own
  goroutine, all at once, so the batch size limit bounds how many run.
  Responses keep the batch's order, and a handler panic is re-raised on the
  caller's goroutine. Handlers, middleware, and the ErrorHandler must be safe
  for concurrent use, as they already had to be whenever requests overlap.
- `NewRequest` / `NewNotification` — construct requests from a `Params` and
  an `ID`.
- `Params` / `NewParams` — a request's params. `NewParams` requires an object
  or an array (§4.2), so a scalar — or a typed nil, which marshals to `null` —
  fails locally instead of as an Invalid Request from the far end. `nil` gives
  zero `Params`, which sends none. `Bytes`, `Decode`, `Map`, and `Slice` read
  them.
- `ID` / `StringID` / `IntID` — a request id, held as its JSON encoding
  so ids compare with `==` and work as map keys. The constructors cannot fail;
  a zero `ID` is a notification. `String` returns the JSON form, so `"1"` and
  `1` stay distinct.
- `Request` — an immutable value read through `Method()`, `Params()`, and
  `ID()`. It decodes itself with `UnmarshalJSONFrom`, so the envelope
  check applies to any `json.Unmarshal` into one, not only the ones a `Server`
  drives. Valid JSON that is not a valid request is an `*InvalidRequestError`.
- `Response` — an immutable value for both shapes the spec allows: exactly
  one of `Result()` and `Error()` is set, and `ID()` is always present.
  `e, ok := resp.Error()` tells the two apart, and `DecodeResult` unmarshals a
  successful result into a target. The zero `Response` means no response
  (`ServeRequest` and `Client.Send` return it for a notification); check `IsZero()`.
  `NewSuccessResponse` / `NewErrorResponse` normalize an empty result or id to
  JSON null, and it writes itself in canonical form with `MarshalJSONTo` and
  reads itself with `UnmarshalJSONFrom`, so any `json.Unmarshal` into one
  checks the spec's invariants; the `Client` decodes every reply that way.
- `DecodeResponses` — parse a batch reply off the wire into a
  `ResponseBatch`, applying those same checks element by element.
- `Server.ServeRequest` — dispatches one decoded `Request` and returns its failure as
  the original Go error, without running the `ErrorHandler`. For callers that
  decode requests or shape errors themselves.
- `Server.ServeMessage` — byte-level entry point for transports that
  work in raw messages (stdio, WebSocket, TCP stream). Handles batch
  messages (JSON arrays) per the spec.
- `MessageServer` / `MessageServerFunc` — the one-method interface
  `ServeMessage` satisfies, mirroring `Sender` on the server side. Transports
  take one, so you can wrap a `Server` with message-level behaviour (logging
  raw traffic, per-message metrics) before mounting it.
- `NewRequestHandler` — the typed pipeline as a free function.
  `NewRequestHandler(fn, opts...)` turns a `Handler` into a `RequestHandler`
  you can reuse, wrap in `Middleware` (e.g. JSON schema validation with
  structured `Error.Data`), or give its own options. Params that do not fit `P` are a `*ParamsError`, sent as Invalid
  params by default; whether the values are *acceptable* is the handler's call.
- `jsonrpchttp` subpackage — `http.Handler` and `Sender` for the HTTP
  transport. The `Sender` POSTs each message and returns the reply body.

The seams are designed so additional transports can be built on top
without changes to the core package.

## Docs

[pkg.go.dev/github.com/rykroon/jsonrpc](https://pkg.go.dev/github.com/rykroon/jsonrpc)
