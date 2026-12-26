package items

import (
	"context"
	"net/http"
	"sync"
	"time"
)

const (
	alertWorkerCount  = 4
	alertPollInterval = 15 * time.Second
	// alertClaimLease outlives one dispatch plus its status update. A claim that is not
	// finished by then (crash, kill) becomes due again.
	alertClaimLease = 30 * time.Second
)

// alertRetryDelays spaces attempts over about 21 hours. A delivery fails for good after the last one.
var alertRetryDelays = []time.Duration{
	30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute,
	2 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

// alertWorker sends due dw_item_alert_deliveries rows. The table is the queue: this type only
// holds the goroutines and the signal that wakes them early.
type alertWorker struct {
	wake chan struct{}
	wg   sync.WaitGroup
}

func newAlertWorker() *alertWorker {
	return &alertWorker{wake: make(chan struct{}, alertWorkerCount)}
}

// StartAlertWorker sends due alert deliveries, including those left by an earlier process, until ctx ends.
func (s *Service) StartAlertWorker(ctx context.Context) {
	for range alertWorkerCount {
		s.alertWorker.wg.Go(func() { s.runAlertWorker(ctx) })
	}
}

// WaitAlertWorker waits for in-flight deliveries after the worker context ends, or until ctx expires.
// A delivery cut off here is claimed again when its lease ends.
func (s *Service) WaitAlertWorker(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.alertWorker.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) wakeAlertWorker() {
	for range alertWorkerCount {
		select {
		case s.alertWorker.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (s *Service) runAlertWorker(ctx context.Context) {
	ticker := time.NewTicker(alertPollInterval)
	defer ticker.Stop()
	for {
		if _, err := s.DeliverDueAlerts(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("alert_delivery_claim_failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.alertWorker.wake:
		case <-ticker.C:
		}
	}
}

// DeliverDueAlerts claims and sends due deliveries one at a time until none are due or ctx ends,
// and returns how many it attempted.
func (s *Service) DeliverDueAlerts(ctx context.Context) (int, error) {
	dispatcher := s.getAlertDispatcher()
	if dispatcher == nil {
		return 0, nil
	}
	attempted := 0
	for ctx.Err() == nil {
		job, ok, err := s.store.ClaimDueAlertDelivery(ctx, s.Now(), alertClaimLease)
		if err != nil || !ok {
			return attempted, err
		}
		s.deliverAlert(context.WithoutCancel(ctx), dispatcher, job)
		attempted++
	}
	return attempted, nil
}

func (s *Service) deliverAlert(ctx context.Context, dispatcher AlertDispatcher, job AlertDeliveryJob) {
	res := dispatcher.Dispatch(ctx, job)
	now := s.Now()
	outcome := AlertOutcomeSent
	dueAt := now
	if res.Err != nil {
		outcome = AlertOutcomeFailed
		if isRetryableAlertFailure(res) && job.Attempt <= len(alertRetryDelays) {
			outcome = AlertOutcomePending
			dueAt = now.Add(alertRetryDelays[job.Attempt-1])
		}
		s.logger.Error("alert_delivery_failed",
			"delivery_uuid", job.DeliveryUUID,
			"item_uuid", job.ItemUUID,
			"rule_type", job.RuleType,
			"channel", job.Channel,
			"attempt", job.Attempt,
			"will_retry", outcome == AlertOutcomePending,
			"status_code", res.StatusCode,
			"error_class", res.ErrorClass,
			"err", res.Err,
		)
	}
	updateCtx, cancel := context.WithTimeout(ctx, defaultAlertDispatchTimeout)
	defer cancel()
	if err := s.store.FinishAlertDelivery(updateCtx, job, outcome, res, dueAt, now); err != nil {
		s.logger.Error("alert_delivery_status_update_failed", "delivery_uuid", job.DeliveryUUID, "err", err)
	}
}

func isRetryableAlertFailure(res AlertDispatchResult) bool {
	if res.ErrorClass == "ssrf_blocked" || res.ErrorClass == "invalid_request" ||
		res.ErrorClass == "channel_unconfigured" || res.ErrorClass == "unsupported_channel" ||
		res.ErrorClass == "missing_recipient" {
		return false
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests {
		return false
	}
	return true
}
