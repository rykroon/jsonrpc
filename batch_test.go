package jsonrpc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type indexParams struct {
	I int `json:"i"`
}

// indexBatch builds a batch of n calls to method, element k carrying id k and
// params {"i":k}.
func indexBatch(method string, n int) []byte {
	elems := make([]string, n)
	for k := range n {
		elems[k] = fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":{"i":%d},"id":%d}`, method, k, k)
	}
	return []byte("[" + strings.Join(elems, ",") + "]")
}

// fixedPlan always returns plan, whatever the batch.
func fixedPlan(plan [][]int) BatchPlanner {
	return func([]Request) [][]int { return plan }
}

// requireIndexReplies checks n successful replies in element order, reply k
// carrying id k and result k.
func requireIndexReplies(t *testing.T, out []byte, n int) {
	t.Helper()
	resps := decodeResponses(t, out)
	require.Len(t, resps, n)
	for k, r := range resps {
		require.False(t, r.isError(), "reply %d: %v", k, r.error)
		require.JSONEq(t, fmt.Sprint(k), r.id.String())
		require.JSONEq(t, fmt.Sprint(k), string(r.result))
	}
}

func TestBuiltInPlanners(t *testing.T) {
	reqs := func(n int) []Request { return make([]Request, n) }

	require.Empty(t, Sequential()(reqs(0)))
	require.Equal(t, [][]int{{0}}, Sequential()(reqs(1)))
	require.Equal(t, [][]int{{0}, {1}, {2}, {3}, {4}}, Sequential()(reqs(5)))

	require.Equal(t, [][]int{{}}, Concurrent()(reqs(0)))
	require.Equal(t, [][]int{{0}}, Concurrent()(reqs(1)))
	require.Equal(t, [][]int{{0, 1, 2, 3, 4}}, Concurrent()(reqs(5)))
}

func TestBatchConcurrentRunsInParallelAndKeepsOrder(t *testing.T) {
	const n = 5
	var arrived atomic.Int32
	all := make(chan struct{})
	// done[k] closes when handler k returns; handler k waits for done[k+1],
	// so the handlers finish in reverse element order.
	done := make([]chan struct{}, n+1)
	for k := range done {
		done[k] = make(chan struct{})
	}
	close(done[n])

	s := NewServer()
	s.SetBatchPlanner(Concurrent())
	s.Register("wait", func(_ context.Context, p indexParams) (int, error) {
		defer close(done[p.I])
		if arrived.Add(1) == n {
			close(all)
		}
		// Every handler must be running at once to get past here.
		select {
		case <-all:
		case <-time.After(5 * time.Second):
			return 0, errors.New("handlers did not run concurrently")
		}
		<-done[p.I+1]
		return p.I, nil
	})

	out, err := s.ServeMessage(context.Background(), indexBatch("wait", n))
	require.NoError(t, err)
	requireIndexReplies(t, out, n)
}

func TestBatchConcurrencyLimit(t *testing.T) {
	const n, limit = 8, 3
	var inFlight, peak atomic.Int32

	s := NewServer()
	s.SetBatchPlanner(Concurrent())
	s.SetBatchConcurrency(limit)
	s.Register("work", func(_ context.Context, p indexParams) (int, error) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		return p.I, nil
	})

	out, err := s.ServeMessage(context.Background(), indexBatch("work", n))
	require.NoError(t, err)
	requireIndexReplies(t, out, n)
	require.Equal(t, int32(limit), peak.Load())
}

// eventLog records handler starts and ends in the order they happen.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, fmt.Sprintf(format, args...))
}

func (l *eventLog) index(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, e := range l.events {
		if e == event {
			return i
		}
	}
	return -1
}

func TestBatchStagesAreBarriers(t *testing.T) {
	var log eventLog
	s := NewServer()
	s.SetBatchPlanner(fixedPlan([][]int{{0, 1}, {2}}))
	s.Register("step", func(_ context.Context, p indexParams) (int, error) {
		log.add("start %d", p.I)
		time.Sleep(10 * time.Millisecond)
		log.add("end %d", p.I)
		return p.I, nil
	})

	out, err := s.ServeMessage(context.Background(), indexBatch("step", 3))
	require.NoError(t, err)
	requireIndexReplies(t, out, 3)

	start2 := log.index("start 2")
	require.Greater(t, start2, log.index("end 0"))
	require.Greater(t, start2, log.index("end 1"))
}

func TestBatchReversedPlanKeepsReplyOrder(t *testing.T) {
	var log eventLog
	s := NewServer()
	s.SetBatchPlanner(fixedPlan([][]int{{4}, {3}, {2}, {1}, {0}}))
	s.Register("step", func(_ context.Context, p indexParams) (int, error) {
		log.add("start %d", p.I)
		return p.I, nil
	})

	out, err := s.ServeMessage(context.Background(), indexBatch("step", 5))
	require.NoError(t, err)
	requireIndexReplies(t, out, 5)
	require.Equal(t, []string{"start 4", "start 3", "start 2", "start 1", "start 0"}, log.events)
}

func TestBatchPlannerSeesOnlyValidRequests(t *testing.T) {
	data := []byte(`[
		{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":"ok"},
		"garbage",
		{"jsonrpc":"2.0","method":"add","params":{"a":0,"b":0}},
		{"jsonrpc":"1.0","method":"add","id":9},
		{"jsonrpc":"2.0","method":"add","params":{"a":5,"b":5},"id":"last"}
	]`)

	want, err := newTestServer(t).ServeMessage(context.Background(), data)
	require.NoError(t, err)

	var methods []string
	s := newTestServer(t)
	s.SetBatchPlanner(func(reqs []Request) [][]int {
		for _, r := range reqs {
			methods = append(methods, r.Method())
		}
		return Concurrent()(reqs)
	})
	got, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	// "garbage" never decodes, so the planner sees the other four, the
	// bad-version request included: rejecting it is Serve's job.
	require.Equal(t, []string{"add", "add", "add", "add"}, methods)
	require.JSONEq(t, string(want), string(got))
}

func TestBatchPlannerNotCalledWithoutValidRequests(t *testing.T) {
	s := NewServer()
	s.SetBatchPlanner(func([]Request) [][]int {
		t.Fatal("planner called for a batch with no valid requests")
		return nil
	})
	out, err := s.ServeMessage(context.Background(), []byte(`[1,2]`))
	require.NoError(t, err)
	require.Len(t, decodeResponses(t, out), 2)
}

func TestBatchPanicIsReraisedAfterStage(t *testing.T) {
	var okRan, laterRan atomic.Bool
	s := NewServer()
	s.SetBatchPlanner(fixedPlan([][]int{{0, 1}, {2}}))
	s.Register("kaboom", func(context.Context, struct{}) (any, error) {
		panic("kaboom")
	})
	s.Register("ok", func(context.Context, struct{}) (any, error) {
		time.Sleep(10 * time.Millisecond)
		okRan.Store(true)
		return nil, nil
	})
	s.Register("later", func(context.Context, struct{}) (any, error) {
		laterRan.Store(true)
		return nil, nil
	})
	data := []byte(`[
		{"jsonrpc":"2.0","method":"kaboom","id":0},
		{"jsonrpc":"2.0","method":"ok","id":1},
		{"jsonrpc":"2.0","method":"later","id":2}
	]`)

	require.PanicsWithValue(t, "kaboom", func() {
		_, _ = s.ServeMessage(context.Background(), data)
	})
	require.True(t, okRan.Load(), "the stage finishes before the panic is raised")
	require.False(t, laterRan.Load(), "no stage runs after a panic")
}

func TestBatchInvalidPlanPanics(t *testing.T) {
	data := indexBatch("add", 3)
	for name, plan := range map[string][][]int{
		"missing":      {{0, 1}},
		"duplicate":    {{0, 1}, {1, 2}},
		"out of range": {{0, 1, 3}},
		"negative":     {{-1, 0, 1, 2}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			s.SetBatchPlanner(fixedPlan(plan))
			require.Panics(t, func() {
				_, _ = s.ServeMessage(context.Background(), data)
			})
		})
	}
}

func TestBatchEmptyStagesAreSkipped(t *testing.T) {
	s := NewServer()
	s.SetBatchPlanner(fixedPlan([][]int{{}, {1}, {}, {0}}))
	s.Register("echo", func(_ context.Context, p indexParams) (int, error) {
		return p.I, nil
	})
	out, err := s.ServeMessage(context.Background(), indexBatch("echo", 2))
	require.NoError(t, err)
	requireIndexReplies(t, out, 2)
}

func TestBatchSetterPanics(t *testing.T) {
	s := NewServer()
	require.Panics(t, func() { s.SetBatchPlanner(nil) })
	require.Panics(t, func() { s.SetBatchConcurrency(-1) })
	require.Panics(t, func() { s.SetMaxBatchSize(-1) })
}

func TestBatchMaxSize(t *testing.T) {
	var calls atomic.Int32
	s := NewServer()
	s.Register("echo", func(_ context.Context, p indexParams) (int, error) {
		calls.Add(1)
		return p.I, nil
	})
	s.SetMaxBatchSize(2)

	t.Run("at the limit", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), indexBatch("echo", 2))
		require.NoError(t, err)
		requireIndexReplies(t, out, 2)
	})

	t.Run("over the limit", func(t *testing.T) {
		calls.Store(0)
		out, err := s.ServeMessage(context.Background(), indexBatch("echo", 3))
		require.NoError(t, err)
		// One Response object, not an array, as for an empty batch.
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
		require.Contains(t, resp.error.Message(), "batch too large")
		require.JSONEq(t, "null", resp.id.String())
		require.Zero(t, calls.Load(), "no element of an oversized batch runs")
	})

	t.Run("zero is unlimited", func(t *testing.T) {
		s.SetMaxBatchSize(0)
		out, err := s.ServeMessage(context.Background(), indexBatch("echo", 3))
		require.NoError(t, err)
		requireIndexReplies(t, out, 3)
	})
}
