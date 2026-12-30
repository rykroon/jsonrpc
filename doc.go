// Package jsonrpc implements JSON-RPC 2.0 with a small, transport-agnostic API:
// message types, a Client, and a Server. Transports live in subpackages such as
// jsonrpchttp.
//
// # Messages
//
// Request, Response, Params, ID, and Error are immutable values that cannot
// hold a state the spec forbids. The zero Response means no response, as for a
// notification; IsZero detects it. IDs compare with == and work as map keys.
//
// Decoding enforces what the spec requires and no more: unknown members are
// ignored, but "params":null and, under json/v2's defaults, duplicate member
// names are rejected. An invalid request is an *InvalidRequestError; malformed
// JSON is a *jsontext.SyntacticError.
//
// # Client
//
// Client wraps a Sender, which moves encoded messages over some transport:
// Server.Sender in-process, jsonrpchttp over HTTP, or your own.
//
//   - Client.Call marshals params, sends, and decodes the result.
//   - Client.Notify sends a notification and expects no response.
//   - Client.Send sends a Request you built and returns the Response as is.
//   - Client.SendBatch sends several Requests as one batch. Their ids must be
//     unique; look replies up with ResponseBatch.Get or DecodeResult.
//
// FromError recovers the Error from a server-reported failure. A reply that is
// valid JSON but not a valid response to the call wraps ErrInvalidResponse.
//
// Call SetIDGenerator and SetOptions before Call or Notify. The options apply
// to params and results only, never to the envelope.
//
// # Server
//
// The server has three layers, each usable without the ones outside it:
//
//   - MessageHandler turns an encoded message, batches included, into validated
//     Requests and encodes the replies.
//   - RequestHandler returns the Response to one Request. Middleware wraps it,
//     and MethodDispatcher is the innermost one, looking methods up by name.
//   - Handler, func(context.Context, P) (R, error), is the method itself.
//
// Server combines them: a message passes through its MessageHandler, the
// ErrorHandler, the middleware given to Server.Use, the MethodDispatcher, and
// the Handler. Without middleware or configuration, a MethodDispatcher is enough:
//
//	md := jsonrpc.MethodDispatcher{}
//	md.Register("add", add)
//	h := jsonrpc.NewMessageHandler(md)
//
// P is a struct or slice, never a scalar; for raw JSON, use Params for P and
// jsontext.Value for R. Omitted params yield the zero P. Params that do not fit
// P are a *ParamsError; validating their values is the Handler's job. A Handler
// gets the whole Request from RequestFromContext.
//
// # Server middleware
//
// Middleware wraps the method lookup, so it also runs for unknown methods and
// can reroute a call by passing next a different Request. Invalid requests never
// reach it. To replace a result, return NewSuccessResponse(result, req.ID()).
// Report a failure as an error: an error Response returned with a nil error
// skips the ErrorHandler.
//
// # Server errors
//
// The ErrorHandler converts errors from handlers and middleware into the Error
// the client sees, once per failure, notifications included. Failures of the
// message itself, such as malformed JSON, are answered by the message layer
// without it; wrap the MessageHandler to observe those.
//
// To report a specific Error from a handler, return its Err:
//
//	return nil, jsonrpc.NewError(-32004, "user not found").Err()
//
// DefaultErrorHandler sends such an Error verbatim, a *ParamsError as Invalid
// params, and anything else as an Internal error carrying its message. A server
// that must not leak internals installs its own:
//
//	s.SetErrorHandler(func(ctx context.Context, req jsonrpc.Request, err error) jsonrpc.Error {
//		if pe, ok := errors.AsType[*jsonrpc.ParamsError](err); ok {
//			return jsonrpc.NewError(jsonrpc.CodeInvalidParams, pe.Err.Error())
//		}
//		if e, ok := jsonrpc.FromError(err); ok {
//			return e // a classified failure is already client-safe
//		}
//		log.Printf("rpc %s: %v", req.Method(), err)
//		return jsonrpc.NewError(jsonrpc.CodeInternalError, "internal error")
//	})
//
// # Server options
//
//   - SetOptions sets the json.Options for params and results, never the
//     envelope. Call it before Register, which also takes per-method options.
//   - SetMaxBatchSize caps a batch's elements: DefaultMaxBatchSize unless set,
//     0 for no limit. A larger batch gets a single Invalid Request error.
//   - SetBatchMode picks BatchSequential, the default, or BatchConcurrent, one
//     goroutine per element. Responses keep the batch's order either way.
//
// # Concurrency
//
// A Server is safe for concurrent use once its methods are registered. Handlers,
// middleware, and the ErrorHandler may run concurrently, so they must be too.
package jsonrpc
