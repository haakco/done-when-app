package items

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
)

type requestIDContextKey struct{}

// WithRequestID attaches requestID to ctx for structured error logging and hooks.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, strings.TrimSpace(requestID))
}

// RequestIDFromContext returns the request ID attached to ctx, if any.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDContextKey{}).(string)
	return id
}

func validateUUID(raw, field string) error {
	if _, err := uuid.Parse(strings.TrimSpace(raw)); err != nil {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid "+field, fmt.Sprintf("%s must be a valid UUID.", field))
	}
	return nil
}

// modelCalcLimiter enforces both a global concurrent calculation cap and a per-link/item cap.
type modelCalcLimiter struct {
	mu        sync.Mutex
	globalMax int
	perKeyMax int
	globalIn  int
	perKeyIn  map[string]int
}

func newModelCalcLimiter(globalMax, perKeyMax int) *modelCalcLimiter {
	if globalMax <= 0 {
		globalMax = 4
	}
	if perKeyMax <= 0 {
		perKeyMax = 2
	}
	return &modelCalcLimiter{
		globalMax: globalMax,
		perKeyMax: perKeyMax,
		perKeyIn:  make(map[string]int),
	}
}

func (l *modelCalcLimiter) tryAcquire(key string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.globalIn >= l.globalMax || l.perKeyIn[key] >= l.perKeyMax {
		return nil, false
	}
	l.globalIn++
	l.perKeyIn[key]++
	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		l.globalIn--
		if l.perKeyIn[key] <= 1 {
			delete(l.perKeyIn, key)
		} else {
			l.perKeyIn[key]--
		}
	}, true
}
