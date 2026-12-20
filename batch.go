package jsonrpc

import (
	"context"
	"fmt"
	"sync"
)

// BatchPlanner decides how a batch's requests run. It returns stages of
// indexes into reqs: the requests of one stage run concurrently, and each
// stage starts once the previous one has finished. Every index must appear
// exactly once, or ServeMessage panics; an empty stage is skipped.
//
// reqs holds only the batch's valid requests, in element order; elements that
// failed to decode have already been answered. A planner only plans: the
// server runs the requests, enforces SetBatchConcurrency, and places each
// reply back at its element's position, so the order of the stages never
// changes the order of the replies.
//
// For example, for five requests [[4],[3],[2],[1],[0]] runs them one at a time
// in reverse, [[0,1,2,3,4]] runs them all at once, and [[0,1,2],[3,4]] runs
// the first three together and then the last two.
type BatchPlanner func(reqs []Request) [][]int

// Sequential runs a batch's requests one at a time, in element order. It is
// the default.
func Sequential() BatchPlanner {
	return func(reqs []Request) [][]int {
		plan := make([][]int, len(reqs))
		for i := range reqs {
			plan[i] = []int{i}
		}
		return plan
	}
}

// Concurrent runs all of a batch's requests at once, within the limit set by
// SetBatchConcurrency. The JSON-RPC specification allows a server to process
// a batch in any order, but a client may still expect a later call to see an
// earlier one's effects; plan with that in mind.
func Concurrent() BatchPlanner {
	return func(reqs []Request) [][]int {
		stage := make([]int, len(reqs))
		for i := range stage {
			stage[i] = i
		}
		return [][]int{stage}
	}
}

// SetBatchPlanner replaces the planner batches run under, Sequential by
// default. Panics on nil.
func (s *Server) SetBatchPlanner(p BatchPlanner) {
	if p == nil {
		panic("jsonrpc: SetBatchPlanner requires a non-nil planner")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batchPlanner = p
}

// SetBatchConcurrency caps how many requests of one stage run at once. Zero,
// the default, means no cap. Panics if n is negative.
func (s *Server) SetBatchConcurrency(n int) {
	if n < 0 {
		panic("jsonrpc: SetBatchConcurrency requires n >= 0")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batchConcurrency = n
}

// SetMaxBatchSize caps the number of elements in a batch. A larger batch is
// answered with a single Invalid Request error and none of it runs. Zero, the
// default, means no cap. Panics if n is negative.
func (s *Server) SetMaxBatchSize(n int) {
	if n < 0 {
		panic("jsonrpc: SetMaxBatchSize requires n >= 0")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxBatchSize = n
}

// validatePlan panics unless plan names every index in [0, n) exactly once.
// A bad plan is a bug in the planner, not something the client did.
func validatePlan(plan [][]int, n int) {
	seen := make([]bool, n)
	count := 0
	for _, stage := range plan {
		for _, i := range stage {
			if i < 0 || i >= n {
				panic(fmt.Sprintf("jsonrpc: BatchPlanner returned index %d for %d requests", i, n))
			}
			if seen[i] {
				panic(fmt.Sprintf("jsonrpc: BatchPlanner returned index %d more than once", i))
			}
			seen[i] = true
			count++
		}
	}
	if count != n {
		for i, ok := range seen {
			if !ok {
				panic(fmt.Sprintf("jsonrpc: BatchPlanner omitted index %d", i))
			}
		}
	}
}

// runStage serves the requests stage names, concurrently when there is more
// than one, writing each reply into its element's slot. Distinct indexes mean
// distinct slots, so the writes need no lock. A handler panic is not
// recovered: once every request of the stage has returned, the first panic is
// raised again on the calling goroutine, so no goroutine can take the process
// down and no later stage runs.
func (s *Server) runStage(ctx context.Context, stage []int, reqs []Request, pos []int, slots []Response, limit int) {
	switch len(stage) {
	case 0:
		return
	case 1:
		i := stage[0]
		slots[pos[i]] = s.Serve(ctx, reqs[i])
		return
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		panicked bool
		panicVal any
	)
	var sem chan struct{}
	if limit > 0 && limit < len(stage) {
		sem = make(chan struct{}, limit)
	}
	for _, i := range stage {
		if sem != nil {
			sem <- struct{}{}
		}
		wg.Go(func() {
			defer func() {
				if sem != nil {
					<-sem
				}
				if r := recover(); r != nil {
					mu.Lock()
					if !panicked {
						panicked, panicVal = true, r
					}
					mu.Unlock()
				}
			}()
			slots[pos[i]] = s.Serve(ctx, reqs[i])
		})
	}
	wg.Wait()
	if panicked {
		panic(panicVal)
	}
}
