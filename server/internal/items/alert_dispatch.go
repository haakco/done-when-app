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
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultAlertDispatchTimeout = 5 * time.Second
	defaultWebhookDNSLookupTime = 3 * time.Second
	defaultAlertQueueSize       = 128
	defaultAlertWorkerCount     = 4
	defaultAlertMaxAttempts     = 3
)

var (
	errWebhookRedirectBlocked = errors.New("webhook redirects are not allowed")
	errWebhookNonPublicIP     = errors.New("webhook destination resolves to a non-public IP address")
	errWebhookSchemeRefused   = errors.New("webhook endpoint must use https")

	nonPublicPrefixes = mustParsePrefixes(
		"0.0.0.0/8",      // Unspecified / current network
		"10.0.0.0/8",     // RFC1918 private
		"100.64.0.0/10",  // CGNAT (RFC6598)
		"127.0.0.0/8",    // Loopback
		"169.254.0.0/16", // Link-local / cloud metadata
		"172.16.0.0/12",  // RFC1918 private
		"192.0.0.0/24",   // IETF protocol assignments
		"192.0.2.0/24",   // TEST-NET-1
		"192.168.0.0/16", // RFC1918 private
		"198.18.0.0/15",  // Benchmarking
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4", // Multicast
		"240.0.0.0/4", // Reserved / broadcast
		"::/128",      // IPv6 unspecified
		"::1/128",     // IPv6 loopback
		"100::/64",    // IPv6 discard
		"2001:db8::/32",
		"64:ff9b::/96",   // NAT64, reaches any IPv4 address
		"64:ff9b:1::/48", // Local-use NAT64
		"2002::/16",      // 6to4, reaches any IPv4 address
		"fc00::/7",       // IPv6 ULA
		"fe80::/10",      // IPv6 link-local
		"ff00::/8",       // IPv6 multicast
	)
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, cidr := range cidrs {
		out = append(out, netip.MustParsePrefix(cidr))
	}
	return out
}

// WebhookIPResolver resolves a hostname into IP addresses for SSRF validation.
type WebhookIPResolver func(ctx context.Context, host string) ([]net.IP, error)

func defaultWebhookIPResolver(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			ips = append(ips, a.IP)
		}
	}
	return ips, nil
}

// isPublicIP returns true only for globally routable unicast public IPv4/IPv6 addresses.
// IPv4-mapped IPv6 addresses (e.g. ::ffff:127.0.0.1) are unmapped before checking.
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast()
}

// ValidateWebhookEndpoint validates that raw is an HTTPS URL whose host does not resolve
// to any private, loopback, link-local, metadata, CGNAT, ULA, unspecified, or multicast IP.
func ValidateWebhookEndpoint(ctx context.Context, raw string) error {
	return validateWebhookEndpointWithPolicy(ctx, raw, false, defaultWebhookIPResolver)
}

func validateWebhookEndpointWithPolicy(ctx context.Context, raw string, allowInsecure bool, resolver WebhookIPResolver) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint is required.")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed == nil || parsed.Hostname() == "" {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must be a valid URL.")
	}
	if parsed.User != nil {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must not contain credentials.")
	}
	if allowInsecure {
		if parsed.Scheme != "https" && parsed.Scheme != "http" {
			return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must be an http or https URL.")
		}
		return nil
	}
	if parsed.Scheme != "https" {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must use https.")
	}
	host := parsed.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must target a public address.")
		}
		return nil
	}
	if resolver == nil {
		resolver = defaultWebhookIPResolver
	}
	lookupCtx, cancel := context.WithTimeout(ctx, defaultWebhookDNSLookupTime)
	defer cancel()
	ips, err := resolver(lookupCtx, host)
	if err != nil || len(ips) == 0 {
		return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint host could not be resolved.")
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid endpoint", "endpoint must resolve to a public address.")
		}
	}
	return nil
}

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
	client        *http.Client
	emailSender   EmailAlertSender
	logger        *slog.Logger
	allowInsecure bool
}

// NewHTTPAlertDispatcher constructs a production SSRF-hardened AlertDispatcher.
// It enforces HTTPS-only webhook targets, refuses redirects, and verifies at connect
// time that resolved IPs are strictly public (preventing DNS rebinding).
func NewHTTPAlertDispatcher(client *http.Client, emailSender EmailAlertSender, logger *slog.Logger) *HTTPAlertDispatcher {
	return NewHTTPAlertDispatcherWithResolver(client, emailSender, logger, defaultWebhookIPResolver)
}

// NewHTTPAlertDispatcherWithResolver constructs an SSRF-hardened AlertDispatcher using a custom IP resolver.
func NewHTTPAlertDispatcherWithResolver(client *http.Client, emailSender EmailAlertSender, logger *slog.Logger, resolver WebhookIPResolver) *HTTPAlertDispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	if resolver == nil {
		resolver = defaultWebhookIPResolver
	}
	timeout := defaultAlertDispatchTimeout
	var baseTransport *http.Transport
	if client != nil {
		if client.Timeout > 0 {
			timeout = client.Timeout
		}
		if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
			baseTransport = tr.Clone()
		}
	}
	if baseTransport == nil {
		baseTransport = http.DefaultTransport.(*http.Transport).Clone()
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	baseTransport.Proxy = nil // a proxy would resolve the host itself and skip the address check
	baseTransport.DialContext = buildSSRFSafeDialContext(dialer, resolver)
	hardened := &http.Client{
		Timeout:   timeout,
		Transport: baseTransport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errWebhookRedirectBlocked
		},
	}
	return &HTTPAlertDispatcher{
		client:        hardened,
		emailSender:   emailSender,
		logger:        logger,
		allowInsecure: false,
	}
}

// NewHTTPAlertDispatcherForTest constructs an HTTPAlertDispatcher that allows http:// and loopback
// destinations for httptest.NewServer unit/integration tests. Redirects remain disabled.
// Never use in production.
func NewHTTPAlertDispatcherForTest(client *http.Client, emailSender EmailAlertSender, logger *slog.Logger) *HTTPAlertDispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	timeout := defaultAlertDispatchTimeout
	var tr http.RoundTripper
	if client != nil {
		if client.Timeout > 0 {
			timeout = client.Timeout
		}
		tr = client.Transport
	}
	testClient := &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errWebhookRedirectBlocked
		},
	}
	return &HTTPAlertDispatcher{
		client:        testClient,
		emailSender:   emailSender,
		logger:        logger,
		allowInsecure: true,
	}
}

func buildSSRFSafeDialContext(dialer *net.Dialer, resolver WebhookIPResolver) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", addr, err)
		}
		if ip := net.ParseIP(host); ip != nil {
			if !isPublicIP(ip) {
				return nil, fmt.Errorf("%w: %s", errWebhookNonPublicIP, ip.String())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		ips, err := resolver(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("resolve webhook host: %w", err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("resolve webhook host: no addresses for %q", host)
		}
		// Reject the connection if ANY resolved IP is non-public (fail closed).
		for _, ip := range ips {
			if !isPublicIP(ip) {
				return nil, fmt.Errorf("%w: %s", errWebhookNonPublicIP, ip.String())
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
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
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed == nil || parsed.Hostname() == "" {
		return AlertDispatchResult{ErrorClass: "invalid_request", Err: errors.New("invalid webhook endpoint")}
	}
	if !d.allowInsecure && parsed.Scheme != "https" {
		return AlertDispatchResult{ErrorClass: "ssrf_blocked", Err: errWebhookSchemeRefused}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return AlertDispatchResult{ErrorClass: "invalid_request", Err: errors.New("invalid webhook endpoint")}
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		// url.Error repeats the endpoint, whose path is the secret of a Slack webhook.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		if errors.Is(err, errWebhookNonPublicIP) || errors.Is(err, errWebhookRedirectBlocked) {
			return AlertDispatchResult{ErrorClass: "ssrf_blocked", Err: err}
		}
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

// alertQueueItem pairs an AlertDeliveryJob with its timestamp and optional batch WaitGroup.
type alertQueueItem struct {
	job     AlertDeliveryJob
	now     time.Time
	batchWG *sync.WaitGroup
}

// alertWorker dispatches alert jobs asynchronously through a bounded queue with limited retries.
type alertWorker struct {
	mu       sync.Mutex
	queue    chan alertQueueItem
	stopCh   chan struct{}
	workerWG sync.WaitGroup
	inFlight sync.WaitGroup
	started  bool
	closed   bool

	svc         *Service
	maxAttempts int
	backoff     []time.Duration
}

func newAlertWorker(svc *Service) *alertWorker {
	return &alertWorker{
		queue:       make(chan alertQueueItem, defaultAlertQueueSize),
		stopCh:      make(chan struct{}),
		svc:         svc,
		maxAttempts: defaultAlertMaxAttempts,
		backoff:     []time.Duration{100 * time.Millisecond, 300 * time.Millisecond},
	}
}

func (w *alertWorker) ensureStartedLocked() {
	if w.started {
		return
	}
	w.started = true
	for range defaultAlertWorkerCount {
		w.workerWG.Add(1)
		go w.loop()
	}
}

func (w *alertWorker) enqueue(jobs []AlertDeliveryJob, now time.Time, batchWG *sync.WaitGroup) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.logPostponed(len(jobs), "worker_closed")
		return
	}
	w.ensureStartedLocked()
	w.mu.Unlock()

	for _, job := range jobs {
		w.inFlight.Add(1)
		if batchWG != nil {
			batchWG.Add(1)
		}
		item := alertQueueItem{job: job, now: now, batchWG: batchWG}
		select {
		case w.queue <- item:
		default:
			w.inFlight.Done()
			if batchWG != nil {
				batchWG.Done()
			}
			w.logPostponed(1, "queue_full")
		}
	}
}

func (w *alertWorker) loop() {
	defer w.workerWG.Done()
	for {
		select {
		case item, ok := <-w.queue:
			if !ok {
				return
			}
			w.processOne(item)
		case <-w.stopCh:
			for {
				select {
				case item, ok := <-w.queue:
					if !ok {
						return
					}
					w.processOne(item)
				default:
					return
				}
			}
		}
	}
}

func (w *alertWorker) processOne(item alertQueueItem) {
	defer w.inFlight.Done()
	if item.batchWG != nil {
		defer item.batchWG.Done()
	}
	dispatcher := w.svc.getAlertDispatcher()
	if dispatcher == nil {
		return
	}

	var res AlertDispatchResult
	attempts := max(1, w.maxAttempts)
	for attempt := range attempts {
		attemptCtx, cancel := context.WithTimeout(context.Background(), defaultAlertDispatchTimeout)
		res = dispatcher.Dispatch(attemptCtx, item.job)
		cancel()
		if res.Err == nil || !isRetryableAlertFailure(res) {
			break
		}
		if attempt+1 < attempts && attempt < len(w.backoff) {
			timer := time.NewTimer(w.backoff[attempt])
			select {
			case <-timer.C:
			case <-w.stopCh:
				timer.Stop()
				break
			}
		}
	}

	outcome := AlertOutcomeSent
	if res.Err != nil {
		outcome = AlertOutcomeFailed
		w.svc.logger.Error("alert_delivery_failed",
			"delivery_uuid", item.job.DeliveryUUID,
			"item_uuid", item.job.ItemUUID,
			"rule_type", item.job.RuleType,
			"channel", item.job.Channel,
			"status_code", res.StatusCode,
			"error_class", res.ErrorClass,
			"err", res.Err,
		)
	}
	updateCtx, cancel := context.WithTimeout(context.Background(), defaultAlertDispatchTimeout)
	defer cancel()
	if err := w.svc.store.UpdateAlertDeliveryOutcome(updateCtx, item.job.DeliveryUUID, outcome, res.StatusCode, res.ErrorClass, item.now); err != nil {
		w.svc.logger.Error("alert_delivery_status_update_failed", "delivery_uuid", item.job.DeliveryUUID, "err", err)
	}
}

// logPostponed records deliveries that stay pending until the maintenance job claims them.
func (w *alertWorker) logPostponed(count int, reason string) {
	w.svc.logger.Warn("alert_delivery_postponed", "count", count, "reason", reason)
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

func (w *alertWorker) drain(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		w.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *alertWorker) close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.stopCh)
	}
	started := w.started
	w.mu.Unlock()
	if !started {
		return nil
	}
	done := make(chan struct{})
	go func() {
		w.workerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
