package hotvalue

import "sync"

// Value is a concurrency-safe live value
type Value[T any] struct {
	mu sync.RWMutex

	value     T
	loaded    bool
	listeners []func(T)
}

// New creates a live value with the content already applied
func New[T any](value T) *Value[T] {
	return &Value[T]{
		value:  value,
		loaded: true,
	}
}

// NewEmpty creates an empty value: nothing is applied yet
func NewEmpty[T any]() *Value[T] {
	return &Value[T]{}
}

// Get returns the value and whether it was applied
func (v *Value[T]) Get() (T, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	return v.value, v.loaded
}

// Loaded reports whether the value was applied
func (v *Value[T]) Loaded() bool {
	_, loaded := v.Get()

	return loaded
}

// Store applies the value and notifies the listeners
func (v *Value[T]) Store(value T) {
	v.mu.Lock()
	v.value = value
	v.loaded = true
	listeners := v.listenersSnapshot()
	v.mu.Unlock()

	notify(listeners, value)
}

// Reset drops the value without notifying the listeners
func (v *Value[T]) Reset() {
	v.mu.Lock()
	v.value = zero[T]()
	v.loaded = false
	v.mu.Unlock()
}

// Clear drops the value and notifies the listeners with nil
func (v *Value[T]) Clear() {
	v.mu.Lock()
	v.value = zero[T]()
	v.loaded = false
	listeners := v.listenersSnapshot()
	v.mu.Unlock()

	notify(listeners, zero[T]())
}

// OnChange registers a listener: with the value applied it is called right away
func (v *Value[T]) OnChange(fn func(T)) {
	v.mu.Lock()
	v.listeners = append(v.listeners, fn)
	value, loaded := v.value, v.loaded
	v.mu.Unlock()

	if loaded {
		fn(value)
	}
}

// listenersSnapshot copies the listener list so they are called outside the lock
func (v *Value[T]) listenersSnapshot() []func(T) {
	out := make([]func(T), len(v.listeners))
	copy(out, v.listeners)

	return out
}

func notify[T any](listeners []func(T), value T) {
	for _, fn := range listeners {
		fn(value)
	}
}

func zero[T any]() T {
	var out T

	return out
}
