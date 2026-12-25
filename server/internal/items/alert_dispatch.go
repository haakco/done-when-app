package items

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const defaultAlertDispatchTimeout = 5 * time.Second

// AlertDeliveryJob describes a single persisted alert delivery ready to dispatch.
type AlertDeliveryJob struct {
	DeliveryUUID   string
	ItemUUID       string
	RuleUUID       string
	RuleType       string
	Crossing       int
	Channel        string
	Endpoint       string
	SigningSecret  string
	RecipientEmail string
	OccurredAt     time.Time
}

// AlertDispatchResult summarizes the outcome of dispatching one alert delivery.
type AlertDispatchResult struct {
	StatusCode int
	ErrorClass string
	Err        error
}

// AlertDispatcher sends alert deliveries over configured transports.
type AlertDispatcher interface {
	ChannelEnabled(channel string) bool
	Dispatch(ctx context.Context, job AlertDeliveryJob) AlertDispatchResult
}

// EmailAlertSender sends an email alert via an external notification service (e.g. Custd Notifications).
type EmailAlertSender func(ctx context.Context, job AlertDeliveryJob) error

// HTTPAlertDispatcher delivers webhook and Slack alerts over HTTP and optional email alerts via EmailAlertSender.
type HTTPAlertDispatcher struct {
	client      *http.Client
	emailSender EmailAlertSender
	logger      *slog.Logger
}

// NewHTTPAlertDispatcher constructs an AlertDispatcher backed by HTTP webhooks/Slack and optional emailSender.
func NewHTTPAlertDispatcher(client *http.Client, emailSender EmailAlertSender, logger *slog.Logger) *HTTPAlertDispatcher {
	if client == nil {
		client = &http.Client{Timeout: defaultAlertDispatchTimeout}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &HTTPAlertDispatcher{
		client:      client,
		emailSender: emailSender,
		logger:      logger,
	}
}

// ChannelEnabled reports whether the given alert channel has a configured transport.
func (d *HTTPAlertDispatcher) ChannelEnabled(channel string) bool {
	switch channel {
	case AlertChannelWebhook, AlertChannelSlack:
		return d != nil && d.client != nil
	case AlertChannelEmail:
		return d != nil && d.emailSender != nil
	default:
		return false
	}
}

// Dispatch delivers job to its configured transport without retrying indefinitely.
func (d *HTTPAlertDispatcher) Dispatch(ctx context.Context, job AlertDeliveryJob) AlertDispatchResult {
	if !d.ChannelEnabled(job.Channel) {
		return AlertDispatchResult{
			ErrorClass: "channel_unconfigured",
			Err:        fmt.Errorf("alert channel %q is not configured", job.Channel),
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, defaultAlertDispatchTimeout)
	defer cancel()
	switch job.Channel {
	case AlertChannelWebhook:
		return d.sendWebhook(sendCtx, job)
	case AlertChannelSlack:
		return d.sendSlack(sendCtx, job)
	case AlertChannelEmail:
		return d.sendEmail(sendCtx, job)
	default:
		return AlertDispatchResult{
			ErrorClass: "unsupported_channel",
			Err:        fmt.Errorf("unsupported alert channel %q", job.Channel),
		}
	}
}

func (d *HTTPAlertDispatcher) sendWebhook(ctx context.Context, job AlertDeliveryJob) AlertDispatchResult {
	payload, err := json.Marshal(struct {
		Event        string `json:"event"`
		DeliveryUUID string `json:"deliveryUuid"`
		ItemUUID     string `json:"itemUuid"`
		RuleUUID     string `json:"ruleUuid"`
		RuleType     string `json:"ruleType"`
		Crossing     int    `json:"crossing"`
		OccurredAt   string `json:"occurredAt"`
	}{
		Event:        "done_when.alert.triggered",
		DeliveryUUID: job.DeliveryUUID,
		ItemUUID:     job.ItemUUID,
		RuleUUID:     job.RuleUUID,
		RuleType:     job.RuleType,
		Crossing:     job.Crossing,
		OccurredAt:   job.OccurredAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return AlertDispatchResult{ErrorClass: "encode_error", Err: err}
	}
	headers := map[string]string{
		"Content-Type":         "application/json",
		"X-DoneWhen-Event":     job.RuleType,
		"X-DoneWhen-Delivery":  job.DeliveryUUID,
		"X-DoneWhen-Signature": signWebhookPayload(job.SigningSecret, payload),
	}
	return d.postJSON(ctx, job.Endpoint, payload, headers)
}

func (d *HTTPAlertDispatcher) sendSlack(ctx context.Context, job AlertDeliveryJob) AlertDispatchResult {
	text := fmt.Sprintf("Done When alert (%s) triggered on item %s (crossing #%d)", job.RuleType, job.ItemUUID, job.Crossing)
	payload, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})
	if err != nil {
		return AlertDispatchResult{ErrorClass: "encode_error", Err: err}
	}
	return d.postJSON(ctx, job.Endpoint, payload, map[string]string{"Content-Type": "application/json"})
}

func (d *HTTPAlertDispatcher) sendEmail(ctx context.Context, job AlertDeliveryJob) AlertDispatchResult {
	if strings.TrimSpace(job.RecipientEmail) == "" {
		return AlertDispatchResult{ErrorClass: "missing_recipient", Err: errors.New("recipient email is empty")}
	}
	if err := d.emailSender(ctx, job); err != nil {
		return AlertDispatchResult{ErrorClass: "email_send_failed", Err: err}
	}
	return AlertDispatchResult{StatusCode: http.StatusAccepted}
}

func (d *HTTPAlertDispatcher) postJSON(ctx context.Context, endpoint string, body []byte, headers map[string]string) AlertDispatchResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return AlertDispatchResult{ErrorClass: "invalid_request", Err: err}
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return AlertDispatchResult{ErrorClass: "network_error", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AlertDispatchResult{
			StatusCode: resp.StatusCode,
			ErrorClass: fmt.Sprintf("http_%d", resp.StatusCode),
			Err:        fmt.Errorf("webhook returned status %d", resp.StatusCode),
		}
	}
	return AlertDispatchResult{StatusCode: resp.StatusCode}
}

func signWebhookPayload(secret string, payload []byte) string {
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
