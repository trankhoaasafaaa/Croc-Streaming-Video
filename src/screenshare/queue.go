package screenshare

import (
	"errors"
	"sync"
	"time"
)

var errBacklog = errors.New("screen video queue exceeded its bounded latency or capacity")

type frameQueue struct {
	mu         sync.Mutex
	frames     []frame
	head, size int
	maxAge     time.Duration
	ready      chan struct{}
}

func newQueue(maxFrames int, maxAge time.Duration) *frameQueue {
	return &frameQueue{frames: make([]frame, maxFrames), maxAge: maxAge, ready: make(chan struct{}, 1)}
}

func (q *frameQueue) push(f frame) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.size == len(q.frames) || (q.size > 0 && time.Since(q.frames[q.head].at) > q.maxAge) {
		return errBacklog
	}
	q.frames[(q.head+q.size)%len(q.frames)] = f
	q.size++
	select {
	case q.ready <- struct{}{}:
	default:
	}
	return nil
}

func (q *frameQueue) pop() (frame, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.size == 0 {
		return frame{}, false
	}
	f := q.frames[q.head]
	q.frames[q.head] = frame{}
	q.head = (q.head + 1) % len(q.frames)
	q.size--
	return f, true
}

func (q *frameQueue) stats() (int, time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.size == 0 {
		return 0, 0
	}
	return q.size, time.Since(q.frames[q.head].at)
}
