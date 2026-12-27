package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
)

// Raw adapts a Handler into a RawHandler, decoding params into P and encoding
// R under opts. Absent params give the zero P; params that do not fit P are a
// *ParamsError. The Handler's own errors pass through. Use it with
// Server.RegisterRaw to give one method its own options.
func Raw[P, R any](fn Handler[P, R], opts ...json.Options) RawHandler {
	return func(ctx context.Context, req Request) (jsontext.Value, error) {
		var p P
		if err := req.Params().Decode(&p, opts...); err != nil {
			return nil, &ParamsError{Err: err}
		}
		r, err := fn(ctx, p)
		if err != nil {
			return nil, err
		}
		out, err := json.Marshal(r, opts...)
		if err != nil {
			return nil, fmt.Errorf("encoding result: %w", err)
		}
		return out, nil
	}
}
