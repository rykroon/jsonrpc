package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"sync"
)

// DefaultMaxBatchSize is NewServer's batch size limit.
const DefaultMaxBatchSize = 100

// BatchMode selects how ServeMessage processes the elements of a batch.
type BatchMode int

const (
	// BatchSequential serves one element at a time, in order. The default.
	BatchSequential BatchMode = iota
	// BatchConcurrent serves every request in its own goroutine, all at once;
	// SetMaxBatchSize bounds how many.
	BatchConcurrent
)

func (m BatchMode) String() string {
	switch m {
	case BatchSequential:
		return "BatchSequential"
	case BatchConcurrent:
		return "BatchConcurrent"
	}
	return fmt.Sprintf("BatchMode(%d)", int(m))
}

// splitBatch splits a batch into its elements. A whole-batch failure
// (malformed, empty, over the limit) is an error carrying an Error. Duplicate
// names are allowed here so they fail per element.
func (s *Server) splitBatch(data jsontext.Value) ([]jsontext.Value, error) {
	var elems []jsontext.Value
	if err := json.Unmarshal(data, &elems, jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, NewError(CodeParseError, err.Error()).Err()
	}
	if len(elems) == 0 {
		return nil, NewError(CodeInvalidRequest, "empty batch").Err()
	}
	s.mu.RLock()
	limit := s.maxBatch
	s.mu.RUnlock()
	if limit > 0 && len(elems) > limit {
		return nil, NewError(CodeInvalidRequest, fmt.Sprintf("batch of %d exceeds limit of %d", len(elems), limit)).Err()
	}
	return elems, nil
}

// serveBatch serves each element under the server's BatchMode and returns the
// non-zero responses in batch order.
func (s *Server) serveBatch(ctx context.Context, elems []jsontext.Value) []Response {
	s.mu.RLock()
	mode := s.batchMode
	s.mu.RUnlock()

	results := make([]Response, len(elems))
	if mode == BatchConcurrent && len(elems) > 1 {
		s.serveConcurrent(ctx, elems, results)
	} else {
		for i, elem := range elems {
			results[i] = s.decodeAndServe(ctx, elem)
		}
	}

	responses := results[:0]
	for _, resp := range results {
		if !resp.IsZero() {
			responses = append(responses, resp)
		}
	}
	return responses
}

// serveConcurrent serves each element in its own goroutine. The first panic
// value is re-raised after all finish, so it reaches the caller instead of
// crashing the process.
func (s *Server) serveConcurrent(ctx context.Context, elems []jsontext.Value, results []Response) {
	var (
		wg       sync.WaitGroup
		panicMu  sync.Mutex
		panicked any
	)
	for i, elem := range elems {
		wg.Go(func() {
			defer func() {
				if v := recover(); v != nil {
					panicMu.Lock()
					if panicked == nil {
						panicked = v
					}
					panicMu.Unlock()
				}
			}()
			results[i] = s.decodeAndServe(ctx, elem)
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
}
