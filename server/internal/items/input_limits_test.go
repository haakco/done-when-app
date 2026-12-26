package items_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/haakco/done-when-app/server/internal/items"
)

func TestBadTextIsRejected(t *testing.T) {
	env := setupRealEnv(t)
	counter := bearer(createCounter(t, env.handler, "Counter", 10, 86400, "").OwnerToken, "")
	model := bearer(createModel(t, env, "Model", "").OwnerToken, "")
	fixed := func(description string) []any {
		return []any{map[string]any{"name": "a", "description": description, "kind": "input", "input": map[string]any{"shape": "fixed", "value": 1}}}
	}
	newCounter := func(project map[string]any) map[string]any {
		base := map[string]any{
			"kind": "deadline_forecast", "name": "n",
			"series": []any{map[string]any{"seriesCode": "s", "name": "s", "unitSlug": "u"}},
			"target": map[string]any{"targetValue": 10},
		}
		for k, v := range project {
			base[k] = v
		}
		return map[string]any{"kind": "measurement_project", "measurementProject": base}
	}
	estimate := func(note string) map[string]any {
		return map[string]any{"lowDate": "2026-12-25T00:00:00Z", "highDate": "2027-01-24T00:00:00Z", "note": note}
	}
	const nul = "a\x00b"
	long := strings.Repeat("x", 1025)
	for name, tc := range map[string]struct {
		method, path string
		headers      map[string]string
		body         any
	}{
		"plan name":           {"POST", "/items", nil, map[string]any{"kind": "plan", "name": nul}},
		"long plan name":      {"POST", "/items", nil, map[string]any{"kind": "plan", "name": long}},
		"project description": {"POST", "/items", nil, newCounter(map[string]any{"description": nul})},
		"series name":         {"POST", "/items", nil, newCounter(map[string]any{"series": []any{map[string]any{"seriesCode": "s", "name": nul, "unitSlug": "u"}}})},
		"target name":         {"POST", "/items", nil, newCounter(map[string]any{"target": map[string]any{"targetValue": 1, "name": nul}})},
		"new model text":      {"POST", "/items", nil, map[string]any{"kind": "uncertainty_model", "uncertaintyModel": map[string]any{"name": "m", "quantities": fixed(nul)}}},
		"renamed item":        {"PATCH", "/item", counter, map[string]any{"name": nul}},
		"long rename":         {"PATCH", "/item", counter, map[string]any{"name": long}},
		"definition of done":  {"PATCH", "/item", counter, map[string]any{"project": map[string]any{"definitionOfDone": nul}}},
		"estimate note":       {"POST", "/item/estimates", counter, estimate(nul)},
		"idempotency key": {"POST", "/item/measurements", counter, map[string]any{"rows": []any{
			map[string]any{"observedAt": "2026-12-20T00:00:00Z", "value": 1, "idempotencyKey": nul},
		}}},
		"run code":      {"POST", "/item/runs", counter, map[string]any{"projectCode": nul}},
		"version note":  {"POST", "/item/model/versions", model, map[string]any{"quantities": fixed(""), "note": nul}},
		"quantity text": {"POST", "/item/model/versions", model, map[string]any{"quantities": fixed(nul)}},
		"copy name":     {"POST", "/item/model/copy", model, map[string]any{"name": nul}},
	} {
		t.Run(name, func(t *testing.T) {
			mustDo(t, env, tc.method, "/api/v1/app"+tc.path, tc.body, tc.headers, http.StatusBadRequest)
		})
	}
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/estimates", estimate("Zażółć 🎉"), counter, http.StatusCreated)
}

func TestHugeModelValueFailsItsQuantityOnly(t *testing.T) {
	env := setupRealEnv(t)
	model := bearer(createModel(t, env, "Model", "").OwnerToken, "")
	saveVersion(t, env, model, map[string]any{"quantities": []any{
		map[string]any{"name": "huge", "kind": "input", "input": map[string]any{"shape": "fixed", "value": 1e308}},
		map[string]any{"name": "fine", "kind": "input", "input": map[string]any{"shape": "fixed", "value": 2}},
	}}, http.StatusCreated)
	runModel(t, env, model, http.StatusCreated)
}

func TestLastOwnerLinkOfUnownedItemStays(t *testing.T) {
	env := setupRealEnv(t)
	remove := func(created items.ItemCreatedDTO, headers map[string]string, want int) {
		t.Helper()
		read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item", nil, headers, http.StatusOK))
		for _, link := range read.Links {
			if link.Role == items.RoleOwner {
				mustDo(t, env, http.MethodDelete, "/api/v1/app/item/links/"+link.LinkUUID, nil, headers, want)
				return
			}
		}
		t.Fatalf("no owner link listed for %s", created.Item.Item.ItemUUID)
	}
	unowned := createCounter(t, env.handler, "Unowned", 10, 86400, "")
	remove(unowned, bearer(unowned.OwnerToken, ""), http.StatusConflict)
	owned := createCounter(t, env.handler, "Owned", 10, 86400, "acct-a")
	remove(owned, bearer(owned.OwnerToken, "acct-a"), http.StatusNoContent)
}

func TestWebhookFailureHidesItsAddress(t *testing.T) {
	const secret = "T000-very-secret"
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	refuse := func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.0.0.1")}, nil }
	d := items.NewHTTPAlertDispatcherWithResolver(nil, nil, logger, refuse)
	for _, endpoint := range []string{"https://hooks.example.com/" + secret, "https://hooks.example.com/" + secret + "%zz"} {
		res := d.Dispatch(t.Context(), items.AlertDeliveryJob{Channel: "webhook", Endpoint: endpoint})
		if res.Err == nil || strings.Contains(res.Err.Error(), secret) {
			t.Fatalf("delivery error must exist and hide the address, got %v", res.Err)
		}
	}
}

func TestWebhookBlocksTranslatedPrivateAddresses(t *testing.T) {
	for _, host := range []string{"[64:ff9b::a9fe:a9fe]", "[64:ff9b:1::a00:1]", "[2002:7f00:1::]"} {
		if err := items.ValidateWebhookEndpoint(t.Context(), "https://"+host+"/hook"); err == nil {
			t.Fatalf("%s must be refused", host)
		}
	}
}

func TestWebhookIgnoresProxy(t *testing.T) {
	base := http.DefaultTransport.(*http.Transport).Clone()
	proxied := false
	base.Proxy = func(*http.Request) (*url.URL, error) {
		proxied = true
		return nil, nil
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	refuse := func(context.Context, string) ([]net.IP, error) { return nil, nil }
	d := items.NewHTTPAlertDispatcherWithResolver(&http.Client{Transport: base}, nil, logger, refuse)
	d.Dispatch(t.Context(), items.AlertDeliveryJob{Channel: "webhook", Endpoint: "https://hooks.example.com/x"})
	if proxied {
		t.Fatal("a proxy would bypass the address check")
	}
}
