package model

import "errors"

// Sentinel domain errors returned by store and service layers.
var (
	ErrNotFound            = errors.New("not found")
	ErrConflict            = errors.New("conflict")
	ErrLimitReached        = errors.New("limit reached")
	ErrRunFinished         = errors.New("meeting run is already finished")
	ErrInvalidInput        = errors.New("invalid input")
	ErrForbidden           = errors.New("forbidden")
	ErrRealtimeUnavailable = errors.New("realtime live updates unavailable")
)
