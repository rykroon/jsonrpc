# Changelog

All notable changes to this project are documented here. Versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html); while the major
version is 0, minor releases may carry breaking changes.

## [Unreleased]

### Added

- **Client-side batching.** **`Client.SendBatch`** sends several requests in
  one message. Collect them in a **`RequestBatch`** with `AddRequest` and pass
  `c.SendBatch(ctx, b...)`. The reply is a **`ResponseBatch`**: `Get(id)`
  finds a response, and `DecodeResult(id, &out, opts...)` decodes one as
  `Call` would. An empty batch and duplicate ids are refused before sending,
  and a batch the server rejects as a whole comes back as an error that
  `FromError` recovers.
- **The server's three layers can be used separately.** `Server` combines them:
  - **`MessageHandler`** and **`MessageHandlerFunc`**: the one-method interface
    `Server.HandleMessage` satisfies, the server-side mirror of `Sender`.
    `jsonrpchttp.Handler.Server` now takes one, so a `Server` can be wrapped
    with message-level behaviour before it is mounted. `Handler{Server: s}`
    compiles unchanged; only code that read the field back as a
    `*jsonrpc.Server` must assert it. **`NewMessageHandler`** makes one from any
    `RequestHandler`.
  - **`MethodDispatcher`**: the method registry on its own, a `RequestHandler`
    that returns a failure as the original Go error.
  - **`ErrorHandlerMiddleware`**: an `ErrorHandler` as `Middleware`. `Server`
    installs its own as the outermost layer.
- **`RequestFromContext`** gives a typed handler the whole `Request`.
- **`Server.Register` takes json/v2 options** for one method, applied after the
  server's.
- **`ParamsError`** reports params that do not fit what a method expects.
  `Params.Decode`, `Map`, and `Slice` return it, so a handler that returns
  their error now answers Invalid params, not Internal error. `Register`'s own
  decode returns it too, instead of an `Error` holding only
  the text, so middleware and an `ErrorHandler` can reach the underlying
  `*json.SemanticError` or `*jsontext.SyntacticError`.
- **`InvalidRequestError`** reports valid JSON that is not a valid request.
  `Request.UnmarshalJSONFrom` returns it; see Changed.
- **`Server.SetMaxBatchSize`** caps the elements in one batch. A larger batch
  is answered with a single Invalid Request error (null id) and no handler
  runs. The default is the new
  **`DefaultMaxBatchSize`** (100); 0 means no limit.
- **`Server.SetBatchMode`** with **`BatchSequential`** (the default, as before)
  and **`BatchConcurrent`**, which serves every batch element in its own
  goroutine, all at once; the batch size limit bounds how many run.
  Responses keep the batch's order. A handler panic in a concurrent batch is
  re-raised, with its original value, on the goroutine that called
  `HandleMessage`. The stack trace then points at the batch code, not the
  handler; recover in middleware to capture the handler's stack.
- Doc comments now state that handlers, middleware, and the `ErrorHandler`
  must be safe for concurrent use.

### Changed

- **`RequestHandler` replaces `RawHandler`**, and `Middleware` wraps it. It is
  an interface and returns a whole `Response` instead of the result's bytes:

  ```go
  // Before
  type RawHandler func(ctx context.Context, req Request) (jsontext.Value, error)
  type Middleware func(next RawHandler) RawHandler
  // After
  type RequestHandler interface {
      HandleRequest(ctx context.Context, req Request) (Response, error)
  }
  type Middleware func(next RequestHandler) RequestHandler
  ```

  | Before | After |
  | --- | --- |
  | `return func(ctx, req) {...}` in middleware | `return RequestHandlerFunc(func(ctx, req) {...})` |
  | `next(ctx, req)` | `next.HandleRequest(ctx, req)` |
  | `return result, nil` | `return NewSuccessResponse(result, req.ID()), nil` |
  | `return nil, err` | `return Response{}, err` |

  The reply keeps the id of the request the server received. An error
  `Response` returned with a nil error is sent as is, without the
  `ErrorHandler`.
- **Methods are always typed `Handler`s.** `Raw` and `Server.RegisterRaw` are
  gone:

  | Before | After |
  | --- | --- |
  | `s.RegisterRaw(name, Raw(fn, opts...))` | `s.Register(name, fn, opts...)` |
  | `s.RegisterRaw(name, h)` | `s.Register(name, func(ctx context.Context, p Params) (jsontext.Value, error) {...})`, with `RequestFromContext(ctx)` for the rest of the request |

- **Middleware is no longer per method.** `Register` takes options, not
  middleware. Pass middleware to `Server.Use` and check `req.Method()`.
- **`Server.Use` middleware wraps the method lookup.** It now runs for unknown
  methods, auth middleware included, and sees the Method not found error.
  Passing `next` a `Request` with another method reroutes the call; before, it
  had no effect on dispatch. The middleware wraps the server once rather than
  each method, so state in its closure is shared by all methods.
- **Custom `ErrorHandler`s must check for `*ParamsError`.** Bad params no longer
  carry an `Error`, so a handler that calls `FromError` and sends anything else
  as an Internal error now reports them as -32603, not -32602. Add this check
  before `FromError`:

  ```go
  if pe, ok := errors.AsType[*jsonrpc.ParamsError](err); ok {
      return jsonrpc.NewError(jsonrpc.CodeInvalidParams, pe.Err.Error())
  }
  ```

  Middleware that uses `FromError` to spot bad params needs the same change.
  `DefaultErrorHandler` does this already, so its responses are unchanged.
- **Unmarshaling into a `Request` no longer returns an `Error`.** Valid JSON
  that is not a valid request, duplicate members included, is an
  `*InvalidRequestError`, and malformed JSON is a `*jsontext.SyntacticError`.
  Code that used `FromError` on the result must match those instead:

  ```go
  if ire, ok := errors.AsType[*jsonrpc.InvalidRequestError](err); ok {
      return jsonrpc.NewError(jsonrpc.CodeInvalidRequest, ire.Err.Error())
  }
  ```

- **The `ErrorHandler` no longer sees invalid messages.** Malformed JSON, an
  invalid request (a wrong version or missing method included), and an empty or
  oversized batch are answered by `HandleMessage` directly, as
  `DefaultErrorHandler` would have. So is middleware that returns a result that
  is not JSON. The `ErrorHandler` now always gets a valid `Request`. To log
  invalid messages, wrap the `MessageHandler`.
- **`Server.ServeMessage` is now `Server.HandleMessage`**, and **`Server.Serve`
  is now `Server.HandleRequest`**:

  ```go
  // Before
  Serve(ctx context.Context, req Request) Response
  // After
  HandleRequest(ctx context.Context, req Request) (Response, error)
  ```

  `HandleRequest` still answers a failure with an error `Response`, and its
  error is always nil. Unlike `Serve`, it does not validate the request or
  what middleware returned, and it returns a `Response` for a notification,
  which must not be sent; `HandleMessage` does all of that.
- **Methods must be registered before serving.** This was already documented,
  but `Server` no longer holds a lock, so registering while it serves is a data
  race.
- **A notification for an unknown method reaches the `ErrorHandler`**, so it can
  be logged. It was silently skipped; there is still no reply.
- **A result that fails to encode** has "encoding result: " before its message.
  It is still an Internal error.
- **`DecodeResponses` returns a `ResponseBatch`** instead of `[]Response`.
  Code that assigns the result to a `[]Response` still compiles.
- **`Sender` now moves bytes.** The Client encodes every request and decodes
  and checks every reply, so a transport no longer touches the envelope:

  ```go
  // Before
  Send(ctx context.Context, req Request) (Response, error)
  // After
  Send(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
  ```

  `SenderFunc` changes the same way, and `Server.Sender()` is now
  `SenderFunc(s.HandleMessage)`, so in-process calls take the real wire path,
  batch limit included. A nil or empty reply means no response. A reply to a
  notification is ignored, so `Client.Send` always returns the zero
  `Response` for one.

  To migrate a custom Sender, drop its marshaling and decoding: send `msg` as
  given and return the raw reply (nil for no response). Wrapping
  `Server.Sender()` or `jsonrpchttp.Sender` still works; a wrapper that
  inspected the `Request` must now `json.Unmarshal` the message into one.
- **Batches are capped at 100 elements by default.** v0.7.0 accepted a batch
  of any size; a larger one is now answered with a single Invalid Request
  error. Call `SetMaxBatchSize(0)` before registering methods to restore the
  old behaviour, or pass a higher limit.
- **Typed handlers no longer pass through an `Error` raised while decoding
  params.** This reverts the v0.7.0 change: any failure to decode params into
  P, including an `Error` returned by P's unmarshaler, is Invalid params.
  Unmarshalers should only check that params fit P; validate their values in
  the handler or in middleware, which can return any `Error`.

## [v0.7.0] — 2026-11-21

### Migrating from v0.6.0

| v0.6.0 | v0.7.0 |
| --- | --- |
| `id, err := c.Call(...)`, `_, err := c.Call(...)` | `err := c.Call(...)`; to know the id, supply it with `SetIDGenerator`, or build the `Request` and use `Send` |

### Changed

- **`Client.Call` returns only `error`.** Most callers discarded the id, and
  Call already checks the response id itself.
- **`Error.WithData` returns the receiver on failure.** If the data cannot be
  marshaled, the returned `Error` is the original one, not a zero `Error`, so
  `e, _ := NewError(code, msg).WithData(v)` safely falls back to the error
  without data.
- **Typed handlers pass through an `Error` raised while decoding params.** An
  `Error` returned (through `Err`) by P's unmarshaler is sent as-is, with its
  own code, message, and data, instead of being flattened into an Invalid
  params message. Other decode failures are still Invalid params.
- `Error` and its `Err` now document that `errors.Is` matches by code alone,
  so unrelated errors sharing a code match each other.

## [v0.6.0] — 2026-11-11

A breaking release. Request ids and params get their own types, `ID` and
`Params`, in place of `jsontext.Value`; `Error`, `Request`, and `Response`
are used by value; and `Error` becomes plain data that no longer implements
`error`, carried as one by `Err()` and recovered with `FromError`, as gRPC's
`status` package does.

### Migrating from v0.5.0

| v0.5.0 | v0.6.0 |
| --- | --- |
| `Request.ID`, `Response.ID` (`jsontext.Value`) | `ID` |
| `Request.Params` (`jsontext.Value`) | `Params` |
| `NewID("abc")`, `MustNewID("abc")` | `StringID("abc")` |
| `NewID(n)`, `MustNewID(n)` | `IntID(n)` |
| `NewParams(v) (jsontext.Value, error)` | `NewParams(v) (Params, error)` |
| `RawHandler func(ctx, jsontext.Value) (jsontext.Value, error)` | `RawHandler func(ctx, Request) (jsontext.Value, error)`; read params with `req.Params()` |
| `string(req.ID)`, `string(req.Params)` | `req.ID.String()`, `req.Params.String()` |
| `len(req.ID) == 0` | `req.ID.IsZero()` |
| `nil` params or id in a constructor | `Params{}` / `ID{}` |
| `e.SetData(v)` | `e, err = e.WithData(v, opts...)` |
| `e.MustSetData(v)` | `e, err = e.WithData(v)` (no panicking variant) |
| `e.Code`, `e.Message`, `e.Data` (fields) | `e.Code()`, `e.Message()`, `e.Data()` (a copy) |
| `Error{Code: c, Message: m, Data: d}` | `NewError(c, m).WithData(v)` |
| `e.UnmarshalData(&v)` | `e.DecodeData(&v)` |
| `resp.Decode(&v)` | `resp.DecodeResult(&v)` |
| `NewError(...) *Error` | `NewError(...) Error` |
| `ErrorHandler func(...) *Error` | `ErrorHandler func(...) Error` |
| `return nil, jsonrpc.NewError(...)` (in a handler or middleware) | `return nil, jsonrpc.NewError(...).Err()` |
| `errors.AsType[*jsonrpc.Error](err)`, `errors.As(err, &e)` | `e, ok := jsonrpc.FromError(err)` |
| `err == ErrNotFound`, `errors.Is(err, ErrNotFound)` | `e, ok := jsonrpc.FromError(err); ok && e.Code() == code`, or `errors.Is(err, ErrNotFound.Err())` |
| `*Request` in `Serve`, `Sender`, `SenderFunc`, `ErrorHandler`, `Client.Send` | `Request` |
| `req.Method`, `req.Params`, `req.ID`, `req.JSONRPC` | `req.Method()`, `req.Params()`, `req.ID()`, `req.JSONRPC()` |
| `&Request{...}` | `NewRequest(...)` / `NewNotification(...)` |
| `*Response` in `Serve`, `Sender`, `SenderFunc`, `Client.Send`, `NewSuccessResponse`, `NewErrorResponse`, `DecodeResponses` | `Response` |
| `resp == nil` (notification) | `resp.IsZero()` |
| `resp.Result`, `resp.ID`, `resp.JSONRPC` | `resp.Result()`, `resp.ID()`, `resp.JSONRPC()` |
| `if resp.Error != nil { use(*resp.Error) }` | `if e, ok := resp.Error(); ok { use(e) }` |
| `&Response{...}` | `NewSuccessResponse(...)` / `NewErrorResponse(...)` |
| `err := c.Call(...)` | `id, err := c.Call(...)` (or `_, err :=`) |

`StringID` and `IntID` cannot fail, so the error handling around `NewID`
goes away. In a `RawHandler` or `Middleware`, read the bytes with
`req.Params().Bytes()`, decode with `req.Params().Decode`, and pass
replacement params on with `NewRequest(req.Method(), p, req.ID())`; the
result stays `jsontext.Value`. A custom
`*Request` unmarshaler or `*Response` marshaler installed through
`Server.SetOptions` no longer has any effect; see below.

### Changed

- **`Request` is a value type with unexported fields.** It is passed by value
  everywhere and read through accessors, so it is never nil and an
  `ErrorHandler` cannot alter it. Build one with `NewRequest` or
  `NewNotification`; an `ErrorHandler` given no request sees the zero value.
- **`Response` is an immutable value type.** Its fields are unexported and
  read through accessors; `Error()` returns a copy and whether one is set,
  and `Result()` returns a copy of the raw bytes.
  `Serve` and `Sender` return the zero `Response`, not nil, for a
  notification; check `IsZero()`.
- **`Error` is a value type that no longer implements `error`.** It is the
  JSON-RPC error object as data, like `Request` and `Response`, and is not
  comparable with `==`: compare by `Code()`, or with `errors.Is` on its
  `Err()`. `NewError`, `WithData`, `ErrorHandler`, and
  `DefaultErrorHandler` use `Error` instead of `*Error`. A handler or
  middleware reports one by returning `e.Err()`, an error of an unexported
  type; `FromError(err)` recovers the `Error` through any `%w` wrapping.
  `Client.Call` returns a server error the same way, and the `ErrorHandler`
  receives decode and dispatch failures that way too. A handler can no longer
  return a typed-nil `*Error`, so the server's guards for it, and for an
  `ErrorHandler` returning nil, are gone.
- **Errors from `Err()` match by code under `errors.Is`.** So
  `errors.Is(err, ErrNotFound.Err())` holds after `WithData`, `%w` wrapping,
  or a round trip through `Client.Call`. Previously `errors.Is` matched only
  the identical `*Error`.
- **`Error.WithData` replaces `SetData` and `MustSetData`.** It returns a
  copy instead of mutating the receiver, so a shared error such as
  `var ErrNotFound = jsonrpc.NewError(...)` can't be changed by one request
  and leak into another. There is no panicking variant; handle the marshal
  error.
- **`Error` is immutable.** Its fields are unexported: build one with
  `NewError` and `WithData`, and read it with `Code()`, `Message()`, and
  `Data()`, which returns a copy, so an `Error` never shares data bytes with
  a caller. `Error` reads and writes its own JSON, and decoding anything but
  an object into it is an error.
- **Decoding methods share one name and signature.** Each is `Decode` plus
  the member it decodes and takes `(into any, opts ...json.Options)`:
  `Response.Decode` is `Response.DecodeResult`, and `Error.UnmarshalData` is
  `Error.DecodeData`, which now accepts options. An absent value leaves
  `into` untouched.
- **`ID` replaces `jsontext.Value` ids; `NewID` and `MustNewID` are removed.**
  `ID` holds its JSON encoding, so ids compare with `==` and work as map keys.
  Decoded string ids are re-escaped minimally so differently escaped ids
  match; numbers are kept verbatim. `String` returns the JSON form, so `"1"`
  and `1` stay distinct.
- **`Params` replaces `jsontext.Value` params** in `Request`, so middleware
  sees params already checked to be an object or array, or absent. A
  `jsontext.Value` passed to `NewParams` is now validated rather than passed
  through unchecked.
- **`RawHandler` receives the `Request`, not just its params.** Middleware,
  server-wide middleware included, can now see the method, the id, and
  whether the call is a notification. Dispatch and the response id still come
  from the request `Serve` received; a `Request` a middleware passes to `next`
  changes only what the handlers after it see.
- **`Client.Call` checks the response id.** A response whose id differs from
  the request's is an error wrapping `ErrInvalidResponse` rather than a
  result, so a misbehaving `Sender` or
  server cannot hand one call another's reply. A null id is still accepted on
  an error response, since that is how a server says it could not read the id.
- **A request whose id is not a string, number, or null fails to decode** as
  Invalid Request, rather than decoding and being rejected by `Serve`. The
  response is the same: Invalid Request with a null id.
- **`Client.Call` and `Notify` refuse an empty method** with an error, without
  sending. Marshaling stays lenient: a `Request` built by hand with an empty
  method still marshals.
- **A `Request` always marshals with `"jsonrpc":"2.0"`**, the zero `Request`
  included.
- **Unknown envelope members in a request are ignored**, as they already were
  in a response, rather than rejected as Invalid Request. The spec does not
  forbid them. Duplicate member names are still Invalid Request.
- **An error object must have `code` and `message` to decode.** `"error":{}`
  in a response is now a decode error rather than an `Error` with code 0.
  The code must be an integer and the message a string; `null` for either is
  an error too.
- `Client.Call` and `Notify` no longer double-prefix a params error: it reads
  `jsonrpc: params must be…` rather than `jsonrpc: marshal params: jsonrpc:
  params must be…`.
- **`Server.SetOptions` is payload-only.** The options govern params into
  `P` and `R` into the result, and no longer reach the envelope: an
  unmarshaler for `Request` or a marshaler for `Response` or `Error` is
  ignored when the server decodes a request or encodes a response. The spec
  fixes the envelope's wire form, and a custom one could put an invalid
  message on the wire.

### Added

- **`ErrInvalidResponse`** — wrapped by every failure where a reply is valid
  JSON but not a valid response to the call: decoding a `Response` (no id,
  both or neither of result and error, a wrong version, duplicate members,
  …), `DecodeResponses` given something other than an array, and
  `Client.Call` receiving no response or one with another request's id. Match
  it with `errors.Is`. Malformed JSON is still reported as a
  `*jsontext.SyntacticError`, so a caller can tell a broken server from a
  broken connection.
- **`Error.Err()` and `FromError(err)`** — convert between an `Error` and the
  `error` that carries it, in the manner of gRPC's `Status.Err` and
  `status.FromError`.
- **`Client.SetIDGenerator(func() ID)`** — replaces the default counter as the
  source of `Call`'s ids. `Call` refuses a zero, null, or fractional id from
  it without sending. Must be called before the first `Call` or `Notify`; nil
  restores the counter.
- **`Client.Call` returns the `ID` it sent**, alongside the error, so a caller
  can correlate or cancel the request. It is returned even when the call fails
  after sending, and is zero if nothing was sent.
- **`Error.WithData` takes trailing `...json.Options`**, matching
  `DecodeData`, so error data can use the same wire form as results.
- **`ID`** — `StringID`, `IntID`, `IsZero`, `IsNull`, `String`, and its own
  `MarshalJSONTo` / `UnmarshalJSONFrom`.
- **`Params`** — `IsObject`, `IsArray`, `IsZero`, `String`, `Bytes` (a
  copy), `Decode`,
  `Map` and `Slice` (members left undecoded, so numbers are not rounded), and
  its own `MarshalJSONTo` / `UnmarshalJSONFrom`.

### Fixed

- **A handler result that is not valid JSON is reported as an error.** `Serve`
  sends it to the `ErrorHandler`, an Internal error by default, instead of
  building a response that cannot be marshaled, which left `ServeMessage`
  callers and HTTP clients with no JSON-RPC reply.
- **`NewSuccessResponse` copies the result**, so changing the caller's bytes
  afterwards no longer changes the `Response`.
- **An `ErrorHandler` can no longer change a response's id.** `Serve` and
  `ServeMessage` read the request id before calling it, so modifying `req`
  does not reach the reply.

## [v0.5.0] — 2026-09-08

A breaking release. The API is now typed-first, every failure routes through
one `ErrorHandler`, and JSON policy on both sides of the wire is set with
`json/v2` options.

### Migrating from v0.4.0

The typed handler is now the unadorned name, since it is the one most methods
use:

| v0.4.0 | v0.5.0 |
| --- | --- |
| `TypedHandler[P, R]` | `Handler[P, R]` |
| `Handler` (raw params/result) | `RawHandler` |
| `Middleware func(Handler) Handler` | `Middleware func(RawHandler) RawHandler` |
| `Server.RegisterHandler(name, h, mw...)` | `Server.RegisterRaw(name, h, mw...)` |
| `Typed(fn)` | `Raw(fn, opts...)` |

`Server.Register` is unchanged in name and now takes a `Handler[P, R]`.

Removed, with no replacement needed:

- `RequestDecoder` and `Server.SetRequestDecoder` — install a `*Request`
  unmarshaler through `Server.SetOptions` instead.
- `DecodeRequest` — `Request` decodes itself; use `json.Unmarshal` into one.
- `DecodeParams` and `MarshalResult` — both only ever served `Raw`, which now
  does the work inline.

### Changed

- **`RawHandler` returns `error`, not `*Error`.** No public signature other
  than `Error`'s own methods traffics in `*Error` any more. Returning an `*Error`
  means "I classified this"; anything else, wrapped with `%w` or not, is left
  to the `ErrorHandler`.
- **`NewID` returns `(jsontext.Value, error)`.** It previously discarded
  `json.Marshal`'s error and returned an empty id — and an empty id is a
  *notification*, so a failed id silently turned a call into fire-and-forget.
  It now also rejects an encoding that is not a JSON string or number, which
  a marshaler on a named type could otherwise produce. `MustNewID` is the
  panicking form for literals and counters; its constraint omits `~`, so a
  named type carrying a marshaler cannot reach it at all and the only
  remaining panic is a string holding invalid UTF-8. Convert to reach it —
  `MustNewID(string(id))` encodes the underlying string and bypasses any
  marshaler — or use `NewID` to have the marshaler honored.
- **`NewParams` rejects params that are not an object or an array**, as §4.2
  requires — a scalar, a `null` (which is what a typed nil marshals to), or an
  empty value is now an error at the call site instead of an Invalid Request
  from the far end.
- **The request decode is strict.** An unknown envelope member, a duplicate
  member name anywhere, a non-string `method` or `jsonrpc`, and non-structured
  `params` (including `"params":null`) are all Invalid Request. Unknown members
  *inside* `params` are still tolerated.
- **`Error.Data` is no longer HTML-escaped.** `SetData`/`MustSetData` moved
  from `encoding/json` to `encoding/json/v2`, so `{"q":"<b>&</b>"}` now goes out
  as written rather than as `{"q":"\u003cb\u003e\u0026\u003c/b\u003e"}`.
  `UnmarshalData` picks up v2's stricter reads, including rejecting duplicate
  member names.
- **`Server.Register` and `Server.RegisterRaw` panic on an empty method name.**
  `Serve` rejects `""` as a missing method before the lookup, so such a handler
  could never have run.
- `NewParams` and `Response.Decode` take trailing `...json.Options`. Existing
  calls are unaffected.

### Added

- **`Server.SetOptions(...json.Options)`** — one JSON policy for all of the
  server's work: the envelope, params into `P`, `R`, and responses. Because the
  options are used as given and json/v2 consults them before a type's own
  methods, an unmarshaler for `*Request` or a marshaler for `*Response` takes
  over the envelope itself. Must be called before any `Register`; for a single
  method use `Raw(fn, opts)` with `RegisterRaw`.
- **`Client.SetOptions(...json.Options)`** — the mirror on the calling side,
  covering the params `Call` and `Notify` marshal and the result `Call`
  decodes, so a client can speak the wire form its server installed. Must be
  called before the first `Call` or `Notify`; `Send` is outside it.
- **`Server.SetErrorHandler(ErrorHandler)`**, with `ErrorHandler` and
  `DefaultErrorHandler` — one seam that turns every error the server reports
  into the client's error object: decode failures, handler errors, and protocol
  failures `Serve` detects. It is also called for notification failures, which
  previously vanished silently.
- **`Request.UnmarshalJSONFrom`, `Response.MarshalJSONTo`, and
  `Response.UnmarshalJSONFrom`** — both types own their wire form, so any
  `json.Marshal` or `json.Unmarshal` of one gets the spec's checks, under v1 or
  v2. A response holding both `result` and `error`, or neither, is refused in
  both directions.
- **`NewSuccessResponse` / `NewErrorResponse`** — normalize an empty result or
  id to JSON null.
- **`DecodeResponses`** — parse a batch reply, applying those checks element by
  element.
- **`MustNewID`** — see above.

## [v0.4.0] — 2026-08-27

Earlier releases predate this changelog; see the git history.

[v0.7.0]: https://github.com/rykroon/jsonrpc/compare/v0.6.0...v0.7.0
[v0.6.0]: https://github.com/rykroon/jsonrpc/compare/v0.5.0...v0.6.0
[v0.5.0]: https://github.com/rykroon/jsonrpc/compare/v0.4.0...v0.5.0
[v0.4.0]: https://github.com/rykroon/jsonrpc/releases/tag/v0.4.0
