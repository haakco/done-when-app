package items_test

import (
	"net/http"
	"testing"

	"github.com/haakco/done-when-app/server/internal/items"
)

func revokeOwnerLink(t *testing.T, env *testEnv, item items.ItemCreatedDTO, user string) {
	t.Helper()
	for _, link := range item.Item.Links {
		if link.Role == items.RoleOwner {
			mustDo(t, env, http.MethodDelete, "/api/v1/app/item/links/"+link.LinkUUID, nil, bearer(item.OwnerToken, user), http.StatusNoContent)
		}
	}
}

func createDashboard(t *testing.T, env *testEnv, user string, members ...items.ItemCreatedDTO) items.ItemCreatedDTO {
	t.Helper()
	dashboard := decode[items.ItemCreatedDTO](t, mustDo(t, env, http.MethodPost, "/api/v1/app/items",
		items.CreateItemRequest{Kind: items.KindLinkCollection, Name: "Dash"}, bearer("", user), http.StatusCreated))
	for _, member := range members {
		mustDo(t, env, http.MethodPost, "/api/v1/app/item/entries", map[string]string{"token": member.OwnerToken}, bearer(dashboard.OwnerToken, user), http.StatusCreated)
	}
	return dashboard
}

func TestAccountOpensMembersThroughItsContainer(t *testing.T) {
	env := setupRealEnv(t)
	member := forecastCounter(t, env, "Member", "acct-b")
	outsider := createCounter(t, env.handler, "Outsider", 10, 86400, "acct-b")
	owner := bearer("", "acct-a")
	id := member.Item.Item.ItemUUID
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+id, nil, owner, http.StatusForbidden)
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+outsider.Item.Item.ItemUUID, nil, owner, http.StatusForbidden)

	plan := createPlan(t, env, "Plan", "acct-a")
	setPlanParts(t, env, bearer(plan.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(member, member.OwnerToken))
	dashboard := createDashboard(t, env, "acct-a", member)

	// Without via, the owning account can also read a member of its own plan or dashboard read-only, never an outsider.
	direct := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+id, nil, owner, http.StatusOK))
	if direct.Item.Role != items.RoleShare || direct.Item.Ownership != items.OwnershipOther || len(direct.Links) != 0 {
		t.Fatalf("direct member read must be a share view, got %+v with links %+v", direct.Item, direct.Links)
	}
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+outsider.Item.Item.ItemUUID, nil, owner, http.StatusForbidden)
	for name, container := range map[string]items.ItemCreatedDTO{"plan": plan, "dashboard": dashboard} {
		t.Run(name, func(t *testing.T) {
			via := "&via=" + container.Item.Item.ItemUUID
			query := "?item=" + id + via
			read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet, "/api/v1/app/item"+query, nil, owner, http.StatusOK))
			if read.Item.Role != items.RoleShare || read.Item.Ownership != items.OwnershipOther || len(read.Links) != 0 {
				t.Fatalf("member must be a share view, got %+v with links %+v", read.Item, read.Links)
			}
			for _, path := range []string{"/item/measurements", "/item/runs", "/forecast/latest", "/forecast/story"} {
				mustDo(t, env, http.MethodGet, "/api/v1/app"+path+query, nil, owner, http.StatusOK)
			}
			problem := decode[items.ProblemError](t, mustDo(t, env, http.MethodPatch, "/api/v1/app/item"+query, map[string]any{"name": "x"}, owner, http.StatusForbidden))
			if problem.Code != items.CodeReadOnlyLink {
				t.Fatalf("write refusal code = %q", problem.Code)
			}
			mustDo(t, env, http.MethodGet, "/api/v1/app/item"+query, nil, bearer("", "acct-b"), http.StatusForbidden)
			mustDo(t, env, http.MethodGet, "/api/v1/app/item"+query, nil, nil, http.StatusUnauthorized)
			mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+outsider.Item.Item.ItemUUID+via, nil, owner, http.StatusNotFound)
			mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+id+"&via=nonsense", nil, owner, http.StatusBadRequest)
			// A link token decides on its own what it opens.
			mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+outsider.Item.Item.ItemUUID+via, nil, bearer(outsider.ShareToken, "acct-a"), http.StatusOK)
			mustDo(t, env, http.MethodGet, "/api/v1/app/item"+query, nil, bearer(outsider.ShareToken, "acct-a"), http.StatusForbidden)
		})
	}

	revokeOwnerLink(t, env, member, "acct-b")
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+id+"&via="+plan.Item.Item.ItemUUID, nil, owner, http.StatusForbidden)
	mustDo(t, env, http.MethodGet, "/api/v1/app/item?item="+id+"&via="+dashboard.Item.Item.ItemUUID, nil, owner, http.StatusNotFound)
}

func TestPartDashboardOpenedByAccountHidesItsTokens(t *testing.T) {
	env := setupRealEnv(t)
	dashboard := createDashboard(t, env, "acct-b", createCounter(t, env.handler, "Member", 10, 86400, "acct-b"))
	plan := createPlan(t, env, "Plan", "acct-a")
	setPlanParts(t, env, bearer(plan.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(dashboard, dashboard.ShareToken))
	read := decode[items.ItemReadDTO](t, mustDo(t, env, http.MethodGet,
		"/api/v1/app/item?item="+dashboard.Item.Item.ItemUUID+"&via="+plan.Item.Item.ItemUUID, nil, bearer("", "acct-a"), http.StatusOK))
	if len(read.LinkCollection.Entries) != 1 || read.LinkCollection.Entries[0].ShareToken != "" {
		t.Fatalf("part dashboard leaked tokens: %+v", read.LinkCollection.Entries)
	}
}

func TestParentPlanReportsANestedPlanItCannotForecast(t *testing.T) {
	env := setupRealEnv(t)
	ready, revoked := forecastCounter(t, env, "Ready", "acct-b"), forecastCounter(t, env, "Revoked", "acct-b")
	child, parent := createPlan(t, env, "Child", "acct-a"), createPlan(t, env, "Parent", "acct-a")
	setPlanParts(t, env, bearer(child.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(ready, ready.ShareToken), planPart(revoked, revoked.OwnerToken))
	setPlanParts(t, env, bearer(parent.OwnerToken, "acct-a"), 1, http.StatusOK, planPart(child, ""))
	if got := planForecast(t, env, bearer(parent.ShareToken, "")); got.Median == "" || len(got.MissingParts) != 0 {
		t.Fatalf("complete child must be forecast, got %+v", got)
	}
	revokeOwnerLink(t, env, revoked, "acct-b")
	got := planForecast(t, env, bearer(parent.ShareToken, ""))
	if got.Median != "" || len(got.MissingParts) != 1 || got.MissingParts[0] != child.Item.Item.ItemUUID {
		t.Fatalf("parent must name the child as missing and give no date, got %+v", got)
	}
}
