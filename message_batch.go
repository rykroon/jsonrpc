package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"sync"
)

// DefaultMaxBatchSize is the batch size limit of NewServer and NewMessageHandler.
const DefaultMaxBatchSize = 100

// BatchMode selects how HandleMessage processes the elements of a batch.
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
// (malformed, empty, over the limit) is an error for messageError. Duplicate
// names are allowed here so they fail per element.
func (mh *messageHandler) splitBatch(data jsontext.Value) ([]jsontext.Value, error) {
	var elems []jsontext.Value
	if err := json.Unmarshal(data, &elems, jsontext.AllowDuplicateNames(true)); err != nil {
		return nil, err
	}
	if len(elems) == 0 {
		return nil, invalidRequest("empty batch")
	}
	if limit := mh.maxBatch; limit > 0 && len(elems) > limit {
		return nil, invalidRequest(fmt.Sprintf("batch of %d exceeds limit of %d", len(elems), limit))
	}
	return elems, nil
}

// handleBatch handles each element under the BatchMode and returns the
// non-zero responses in batch order.
func (mh *messageHandler) handleBatch(ctx context.Context, elems []jsontext.Value) []Response {
	results := make([]Response, len(elems))
	if mh.batchMode == BatchConcurrent && len(elems) > 1 {
		mh.handleConcurrent(ctx, elems, results)
	} else {
		for i, elem := range elems {
			results[i] = mh.decodeAndHandle(ctx, elem)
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

// handleConcurrent handles each element in its own goroutine. The first panic
// value is re-raised after all finish, so it reaches the caller instead of
// crashing the process.
func (mh *messageHandler) handleConcurrent(ctx context.Context, elems []jsontext.Value, results []Response) {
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
			results[i] = mh.decodeAndHandle(ctx, elem)
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
}
