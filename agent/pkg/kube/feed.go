package kube

import (
	"maps"
	"slices"
	"sync"

	"google.golang.org/protobuf/proto"
)

// Feed keeps the latest status of every watched object and forwards each change to the attached
// sink. A reconnected sync stream replays all of them or the ones the API asks for.
type Feed[T proto.Message] struct {
	// order serializes forwarding with Attach's replay and with Freeze, so a sink never receives
	// a status out of order and an inventory sent under Freeze is never older than a status
	// already forwarded.
	order    sync.Mutex
	mu       sync.Mutex
	statuses map[string]T
	sink     func(T)
	sinkID   uint64
}

func NewFeed[T proto.Message]() *Feed[T] {
	return &Feed[T]{statuses: make(map[string]T)}
}

// Attach replays every known status to sink, forwards later changes to it in place of the
// previous sink, and returns a function that detaches it.
func (f *Feed[T]) Attach(sink func(T)) func() {
	f.order.Lock()
	defer f.order.Unlock()

	detach := f.Forward(sink)
	f.mu.Lock()
	snapshot := slices.Collect(maps.Values(f.statuses))
	f.mu.Unlock()
	for _, status := range snapshot {
		sink(status)
	}
	return detach
}

// Forward sends later changes to sink in place of the previous sink, and returns a function that detaches it.
func (f *Feed[T]) Forward(sink func(T)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sinkID++
	id := f.sinkID
	f.sink = sink
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sinkID == id {
			f.sink = nil
		}
	}
}

// Publish records status as the latest for key and forwards it unless it equals the previous one.
func (f *Feed[T]) Publish(key string, status T) {
	f.order.Lock()
	defer f.order.Unlock()

	f.mu.Lock()
	previous, ok := f.statuses[key]
	if ok && proto.Equal(previous, status) {
		f.mu.Unlock()
		return
	}
	f.statuses[key] = status
	sink := f.sink
	f.mu.Unlock()

	if sink != nil {
		sink(status)
	}
}

// Latest returns the latest status of key, and the zero value while it has none.
func (f *Feed[T]) Latest(key string) T {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses[key]
}

// Resend forwards the latest status of key again.
func (f *Feed[T]) Resend(key string) {
	f.order.Lock()
	defer f.order.Unlock()

	f.mu.Lock()
	status, ok := f.statuses[key]
	sink := f.sink
	f.mu.Unlock()
	if ok && sink != nil {
		sink(status)
	}
}

func (f *Feed[T]) Forget(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.statuses, key)
}

// Freeze runs fn while no status is forwarded or replayed.
func (f *Feed[T]) Freeze(fn func() error) error {
	f.order.Lock()
	defer f.order.Unlock()
	return fn()
}
