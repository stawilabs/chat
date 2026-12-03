// Package resilience guards calls to external services with a circuit
// breaker, so a dependency outage fails fast instead of tying up workers.
package resilience

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// State represents the circuit breaker state.
type State int32

const (
	StateClosed   State = iota // Normal operation, tracking failures
	StateOpen                  // Failing fast, not calling service
	StateHalfOpen              // Testing if service recovered
)

func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half-open"
	default:
		return "unknown"
	}
}

// ErrCircuitOpen is returned when the circuit breaker is open and rejects the request.
var ErrCircuitOpen = errors.New("circuit breaker is open")

// Settings configures a CircuitBreaker.
type Settings struct {
	// Name identifies this circuit breaker for logging.
	Name string

	// MaxFailures is the number of consecutive failures before the circuit opens.
	MaxFailures int64

	// ResetTimeout is how long the circuit stays open before transitioning to half-open.
	ResetTimeout time.Duration

	// HalfOpenMaxRequests is the number of successful requests in half-open
	// state before the circuit closes again. It also bounds how many trial
	// requests may be in flight at once while half-open.
	HalfOpenMaxRequests int64

	// IsFailure decides whether an error counts against the circuit. Errors
	// that say nothing about the dependency's health (a bad request, a caller
	// that cancelled) should return false. Nil counts every error.
	IsFailure func(err error) bool

	// OnStateChange is called when the circuit breaker changes state.
	OnStateChange func(name string, from, to State)
}

const (
	defaultMaxFailures         = 5
	defaultResetTimeoutSeconds = 30
	defaultHalfOpenMaxRequests = 3
)

// DefaultSettings returns sensible defaults for a circuit breaker.
func DefaultSettings(name string) Settings {
	return Settings{
		Name:                name,
		MaxFailures:         defaultMaxFailures,
		ResetTimeout:        defaultResetTimeoutSeconds * time.Second,
		HalfOpenMaxRequests: defaultHalfOpenMaxRequests,
	}
}

// CircuitBreaker implements the circuit breaker pattern to prevent cascading
// failures when external services become unavailable.
type CircuitBreaker struct {
	settings Settings

	mu              sync.Mutex
	state           State
	failures        int64
	successes       int64
	halfOpenActive  int64
	lastStateChange time.Time
	// generation increments on every state change, so a request admitted in
	// one state cannot settle the bookkeeping of a later one.
	generation uint64

	// Metrics (atomic for lock-free reads)
	totalRequests  atomic.Int64
	totalRejected  atomic.Int64
	totalSuccesses atomic.Int64
	totalFailures  atomic.Int64
}

// NewCircuitBreaker creates a new circuit breaker with the given settings.
func NewCircuitBreaker(settings Settings) *CircuitBreaker {
	defaults := DefaultSettings(settings.Name)
	if settings.MaxFailures <= 0 {
		settings.MaxFailures = defaults.MaxFailures
	}
	if settings.ResetTimeout <= 0 {
		settings.ResetTimeout = defaults.ResetTimeout
	}
	if settings.HalfOpenMaxRequests <= 0 {
		settings.HalfOpenMaxRequests = defaults.HalfOpenMaxRequests
	}

	return &CircuitBreaker{
		settings:        settings,
		state:           StateClosed,
		lastStateChange: time.Now(),
	}
}

// Execute runs the given function through the circuit breaker.
// Returns ErrCircuitOpen if the circuit is open and the request is rejected.
func (cb *CircuitBreaker) Execute(fn func() error) error {
	cb.totalRequests.Add(1)

	generation, ok := cb.allowRequest()
	if !ok {
		cb.totalRejected.Add(1)
		return ErrCircuitOpen
	}

	err := fn()
	switch {
	case err == nil:
		cb.recordSuccess(generation)
	case cb.settings.IsFailure == nil || cb.settings.IsFailure(err):
		cb.recordFailure(generation)
	default:
		// Not the dependency's fault: release the trial slot without a verdict.
		cb.release(generation)
	}
	return err
}

// State returns the current circuit breaker state.
func (cb *CircuitBreaker) State() State {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return cb.currentState()
}

// Name returns the circuit breaker name.
func (cb *CircuitBreaker) Name() string {
	return cb.settings.Name
}

// Metrics returns a snapshot of circuit breaker metrics.
func (cb *CircuitBreaker) Metrics() CircuitBreakerMetrics {
	cb.mu.Lock()
	state := cb.currentState()
	failures := cb.failures
	cb.mu.Unlock()

	return CircuitBreakerMetrics{
		Name:                cb.settings.Name,
		State:               state,
		TotalRequests:       cb.totalRequests.Load(),
		TotalRejected:       cb.totalRejected.Load(),
		TotalSuccesses:      cb.totalSuccesses.Load(),
		TotalFailures:       cb.totalFailures.Load(),
		ConsecutiveFailures: failures,
	}
}

// CircuitBreakerMetrics contains circuit breaker statistics.
type CircuitBreakerMetrics struct {
	Name                string
	State               State
	TotalRequests       int64
	TotalRejected       int64
	TotalSuccesses      int64
	TotalFailures       int64
	ConsecutiveFailures int64
}

// currentState returns the effective state, accounting for timeout transitions.
// Must be called with cb.mu held.
func (cb *CircuitBreaker) currentState() State {
	if cb.state == StateOpen && time.Since(cb.lastStateChange) >= cb.settings.ResetTimeout {
		cb.setState(StateHalfOpen)
	}
	return cb.state
}

// allowRequest determines if a request should be allowed through and returns
// the generation it was admitted under.
func (cb *CircuitBreaker) allowRequest() (uint64, bool) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.currentState() {
	case StateOpen:
		return cb.generation, false
	case StateHalfOpen:
		// Only a bounded number of trial requests may be in flight at once.
		if cb.successes+cb.halfOpenActive >= cb.settings.HalfOpenMaxRequests {
			return cb.generation, false
		}
		cb.halfOpenActive++
		return cb.generation, true
	case StateClosed:
		return cb.generation, true
	default:
		return cb.generation, true
	}
}

// releaseLocked frees a half-open trial slot taken in the current generation
// and reports whether the request belongs to it. Must be called with cb.mu held.
func (cb *CircuitBreaker) releaseLocked(generation uint64) bool {
	if generation != cb.generation {
		return false
	}
	if cb.state == StateHalfOpen && cb.halfOpenActive > 0 {
		cb.halfOpenActive--
	}
	return true
}

// release frees a trial slot for a request whose error does not count.
func (cb *CircuitBreaker) release(generation uint64) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.releaseLocked(generation)
}

// recordSuccess records a successful execution.
func (cb *CircuitBreaker) recordSuccess(generation uint64) {
	cb.totalSuccesses.Add(1)
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if !cb.releaseLocked(generation) {
		return
	}
	switch cb.currentState() {
	case StateClosed:
		cb.failures = 0
	case StateHalfOpen:
		cb.successes++
		if cb.successes >= cb.settings.HalfOpenMaxRequests {
			cb.setState(StateClosed)
		}
	case StateOpen:
		// No action needed - shouldn't reach here as open state rejects requests
	}
}

// recordFailure records a failed execution.
func (cb *CircuitBreaker) recordFailure(generation uint64) {
	cb.totalFailures.Add(1)
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if !cb.releaseLocked(generation) {
		return
	}
	switch cb.currentState() {
	case StateClosed:
		cb.failures++
		if cb.failures >= cb.settings.MaxFailures {
			cb.setState(StateOpen)
		}
	case StateHalfOpen:
		// Any failure in half-open state reopens the circuit
		cb.setState(StateOpen)
	case StateOpen:
		// No action needed - shouldn't reach here as open state rejects requests
	}
}

// setState transitions to a new state.
// Must be called with cb.mu held.
func (cb *CircuitBreaker) setState(newState State) {
	if cb.state == newState {
		return
	}

	oldState := cb.state
	cb.state = newState
	cb.failures = 0
	cb.successes = 0
	cb.halfOpenActive = 0
	cb.generation++
	cb.lastStateChange = time.Now()

	if cb.settings.OnStateChange != nil {
		go cb.settings.OnStateChange(cb.settings.Name, oldState, newState)
	}
}
