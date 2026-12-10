package server

// slots is a counting semaphore that never blocks: callers that find it full answer "busy".
type slots chan struct{}

func (s slots) acquire() bool {
	select {
	case s <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s slots) release() { <-s }
