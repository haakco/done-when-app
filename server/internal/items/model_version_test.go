package items_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/haakco/done-when-app/server/internal/items"
)

func createModel(t *testing.T, env *testEnv, name, user string) items.ItemCreatedDTO {
	t.Helper()
	return decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindUncertaintyModel, UncertaintyModel: &items.CreateModelRequest{Name: name},
	}, bearer("", user), http.StatusCreated))
}

func boundQuantity(name string, source items.ItemCreatedDTO) map[string]any {
	return map[string]any{"name": name, "kind": "input", "input": map[string]any{
		"shape":  "bound",
		"source": map[string]string{"kind": "counter_forecast", "projectUuid": source.Item.Item.ItemUUID, "field": "rate_per_day"},
	}}
}

func forecastCounter(t *testing.T, env *testEnv, name, user string) items.ItemCreatedDTO {
	t.Helper()
	counter := createCounter(t, env.handler, name, 10, 86400, user)
	addReadings(t, env, counter.OwnerToken, 1, 2, 3)
	mustDo(t, env, http.MethodPost, "/api/v1/app/forecast/runs", items.RunForecastRequest{}, bearer(counter.OwnerToken, ""), http.StatusCreated)
	return counter
}

func saveVersion(t *testing.T, env *testEnv, headers map[string]string, body map[string]any, want int) string {
	t.Helper()
	return mustDo(t, env, http.MethodPost, "/api/v1/app/item/model/versions", body, headers, want).Body.String()
}

func runModel(t *testing.T, env *testEnv, headers map[string]string, want int) {
	t.Helper()
	mustDo(t, env, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, headers, want)
}

func TestModelVersionCarriesLinksForward(t *testing.T) {
	env := setupRealEnv(t)
	first, second := forecastCounter(t, env, "First", "acct-b"), forecastCounter(t, env, "Second", "acct-b")
	model := bearer(createModel(t, env, "Model", "").OwnerToken, "")
	one, two := boundQuantity("one", first), boundQuantity("two", second)

	saveVersion(t, env, model, map[string]any{"quantities": []any{one}, "counterLinks": []string{first.ShareToken}}, http.StatusCreated)
	runModel(t, env, model, http.StatusCreated)
	saveVersion(t, env, model, map[string]any{"quantities": []any{one}}, http.StatusCreated)
	runModel(t, env, model, http.StatusCreated)
	// Linking a second counter keeps the first link.
	saveVersion(t, env, model, map[string]any{"quantities": []any{one, two}, "counterLinks": []string{second.ShareToken}}, http.StatusCreated)
	runModel(t, env, model, http.StatusCreated)
	// An empty list removes every link, and later versions do not bring it back.
	saveVersion(t, env, model, map[string]any{"quantities": []any{one}, "counterLinks": []string{}}, http.StatusCreated)
	runModel(t, env, model, http.StatusForbidden)
	saveVersion(t, env, model, map[string]any{"quantities": []any{one}}, http.StatusCreated)
	runModel(t, env, model, http.StatusForbidden)
}

func TestModelVersionExpectedVersion(t *testing.T) {
	env := setupRealEnv(t)
	model := bearer(createModel(t, env, "Model", "").OwnerToken, "")
	fixed := []any{map[string]any{"name": "x", "kind": "input", "input": map[string]any{"shape": "fixed", "value": 1}}}
	save := func(expected any, want int) string {
		body := map[string]any{"quantities": fixed}
		if expected != nil {
			body["expectedVersion"] = expected
		}
		return saveVersion(t, env, model, body, want)
	}
	save(0, http.StatusCreated)
	if got := doReq(t, env.handler, http.MethodPost, "/api/v1/app/item/model/versions", map[string]any{"quantities": fixed, "expectedVersion": 0}, model); got.Code != http.StatusConflict ||
		decode[items.ProblemError](t, got).Code != items.CodeConflict {
		t.Fatalf("stale save: got %d %s", got.Code, got.Body.String())
	}
	save(1, http.StatusCreated)
	save(nil, http.StatusCreated)
	save(2, http.StatusConflict)
	save(3, http.StatusCreated)
}

func TestModelVersionLimitsLinks(t *testing.T) {
	env := setupRealEnv(t)
	model := bearer(createModel(t, env, "Model", "").OwnerToken, "")
	links := make([]string, 101)
	for i := range links {
		links[i] = fmt.Sprintf("token-%d", i)
	}
	fixed := []any{map[string]any{"name": "x", "kind": "input", "input": map[string]any{"shape": "fixed", "value": 1}}}
	saveVersion(t, env, model, map[string]any{"quantities": fixed, "counterLinks": links}, http.StatusBadRequest)
	saveVersion(t, env, model, map[string]any{"quantities": fixed, "counterLinks": links[:100]}, http.StatusCreated)
}

func TestModelLinkHolderCannotBindOwnersOtherItems(t *testing.T) {
	env := setupRealEnv(t)
	private := forecastCounter(t, env, "Private", "acct-a")
	model := createModel(t, env, "Model", "acct-a")
	body := map[string]any{"quantities": []any{boundQuantity("secret", private)}}
	saveVersion(t, env, bearer(model.OwnerToken, ""), body, http.StatusForbidden)
	saveVersion(t, env, bearer(model.OwnerToken, "acct-a"), body, http.StatusCreated)
	// The holder may keep a source that the owner already bound.
	saveVersion(t, env, bearer(model.OwnerToken, ""), body, http.StatusCreated)
	runModel(t, env, bearer(model.OwnerToken, ""), http.StatusCreated)
}

func TestModelRenameChangesModelName(t *testing.T) {
	env := setupRealEnv(t)
	model := createModel(t, env, "Before", "acct-a")
	read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodPatch, "/api/v1/app/item", map[string]string{"name": "After"}, bearer(model.OwnerToken, ""), http.StatusOK))
	if read.UncertaintyModel.Name != "After" {
		t.Fatalf("model name = %q, want After", read.UncertaintyModel.Name)
	}
}

func TestModelRunUsesOnlyRecordedAuthority(t *testing.T) {
	env := setupRealEnv(t)
	source := forecastCounter(t, env, "Source", "acct-a")
	quantities := []any{boundQuantity("input", source)}
	model := createModel(t, env, "Model", "acct-a")
	holder, owner := bearer(model.OwnerToken, ""), bearer(model.OwnerToken, "acct-a")

	saveVersion(t, env, owner, map[string]any{"quantities": quantities, "counterLinks": []string{source.OwnerToken}}, http.StatusCreated)
	runModel(t, env, holder, http.StatusCreated)
	revokeOwnerLink(t, env, source, "acct-a")
	refused := mustDo(t, env, http.MethodPost, "/api/v1/app/models/runs", items.ModelRunRequest{Seed: 1, SampleCount: 50}, holder, http.StatusForbidden)
	if problem := decode[items.ProblemError](t, refused); problem.Code != items.CodeLinkRefused || !strings.Contains(problem.Detail, `"input"`) {
		t.Fatalf("refusal must name the input, got %+v", problem)
	}
	// Saving again gives a link holder nothing back, while the owner still reads their own item.
	saveVersion(t, env, holder, map[string]any{"quantities": quantities}, http.StatusCreated)
	runModel(t, env, holder, http.StatusForbidden)
	runModel(t, env, owner, http.StatusCreated)
	// The owner binding it by ownership opens it to link holders again.
	saveVersion(t, env, owner, map[string]any{"quantities": quantities}, http.StatusCreated)
	runModel(t, env, holder, http.StatusCreated)
}

func TestClaimedModelDoesNotOpenItsNewOwnersItems(t *testing.T) {
	env := setupRealEnv(t)
	private := forecastCounter(t, env, "Private", "acct-a")
	model := createModel(t, env, "Trap", "")
	holder := bearer(model.OwnerToken, "")
	saveVersion(t, env, holder, map[string]any{"quantities": []any{boundQuantity("secret", private)}}, http.StatusCreated)
	mustDo(t, env, http.MethodPost, "/api/v1/app/item/claim", nil, bearer(model.OwnerToken, "acct-a"), http.StatusOK)
	runModel(t, env, holder, http.StatusForbidden)
}

func TestCreatedModelKeepsItsOwnersAuthority(t *testing.T) {
	env := setupRealEnv(t)
	source := forecastCounter(t, env, "Source", "acct-a")
	created := decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items", map[string]any{
		"kind": "uncertainty_model", "uncertaintyModel": map[string]any{"name": "M", "quantities": []any{boundQuantity("input", source)}},
	}, bearer("", "acct-a"), http.StatusCreated))
	runModel(t, env, bearer(created.OwnerToken, ""), http.StatusCreated)
}
