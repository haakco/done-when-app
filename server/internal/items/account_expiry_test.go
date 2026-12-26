package items_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/haakco/done-when-app/server/internal/items"
)

func TestAccountItemsNeverExpireWhileAnonymousItemsStillExpire(t *testing.T) {
	env := setupTestEnv(t)
	h := env.handler

	acctHdr := map[string]string{items.UserTokenHeader: "acct-a"}

	// 1. Item created while signed in never expires.
	owned := createCounter(t, h, "Account Counter", 20, items.DefaultIdleExpirySeconds, "acct-a")
	if owned.Item.Item.ExpiresAt != "" {
		t.Fatalf("owned item expiresAt = %q, want empty string", owned.Item.Item.ExpiresAt)
	}

	// 2. Anonymous item gets an expiry and stops expiring once claimed into an account.
	claimed := createCounter(t, h, "Claimed Counter", 20, items.DefaultIdleExpirySeconds, "")
	if claimed.Item.Item.ExpiresAt == "" {
		t.Fatal("anonymous item expected non-empty expiresAt before claim")
	}
	claimRec := doReq(t, h, http.MethodPost, "/api/v1/app/item/claim", nil, map[string]string{
		"Authorization":       "Bearer " + claimed.OwnerToken,
		items.UserTokenHeader: "acct-a",
	})
	if claimRec.Code != http.StatusOK {
		t.Fatalf("claim item: %d %s", claimRec.Code, claimRec.Body.String())
	}
	var claimedRead items.ItemReadDTO
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimedRead); err != nil {
		t.Fatalf("unmarshal claimed read: %v", err)
	}
	if claimedRead.Item.ExpiresAt != "" {
		t.Fatalf("claimed item expiresAt = %q, want empty string", claimedRead.Item.ExpiresAt)
	}

	// 3. Anonymous item that stays unowned still expires after its idle window.
	anon := createCounter(t, h, "Anonymous Counter", 20, items.DefaultIdleExpirySeconds, "")
	if anon.Item.Item.ExpiresAt == "" {
		t.Fatal("anonymous item expected non-empty expiresAt")
	}

	// Put the account item inside an account plan and account dashboard so container reads are proven too.
	planRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindPlan,
		Name: "Account Plan",
	}, acctHdr)
	if planRec.Code != http.StatusCreated {
		t.Fatalf("create plan: %d %s", planRec.Code, planRec.Body.String())
	}
	var plan items.ItemCreatedDTO
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)
	if plan.Item.Item.ExpiresAt != "" {
		t.Fatalf("account plan expiresAt = %q, want empty string", plan.Item.Item.ExpiresAt)
	}
	if r := doReq(t, h, http.MethodPatch, "/api/v1/app/item/plan?item="+plan.Item.Item.ItemUUID, items.PlanUpdateRequest{
		ExpectedRevision: 1,
		Parts:            []items.PlanUpdatePartRequest{{ItemUUID: owned.Item.Item.ItemUUID, Required: true}},
	}, acctHdr); r.Code != http.StatusOK {
		t.Fatalf("update plan: %d %s", r.Code, r.Body.String())
	}

	dashRec := doReq(t, h, http.MethodPost, "/api/v1/app/items", items.CreateItemRequest{
		Kind: items.KindLinkCollection,
		Name: "Account Dash",
	}, acctHdr)
	if dashRec.Code != http.StatusCreated {
		t.Fatalf("create dashboard: %d %s", dashRec.Code, dashRec.Body.String())
	}
	var dash items.ItemCreatedDTO
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	if r := doReq(t, h, http.MethodPost, "/api/v1/app/item/entries?item="+dash.Item.Item.ItemUUID, items.AddEntryRequest{
		Token: owned.ShareToken,
	}, acctHdr); r.Code != http.StatusCreated {
		t.Fatalf("add dashboard entry: %d %s", r.Code, r.Body.String())
	}

	// Advance clock 30 days past the 7-day default expiry without writing to any item.
	env.nowNano.Store(env.svc.Now().Add(30 * 24 * time.Hour).UnixNano())
	deleted, err := env.svc.ExpireIdle(t.Context(), env.svc.Now())
	if err != nil {
		t.Fatalf("expire idle: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("ExpireIdle deleted %d items, want 1 (only the anonymous item)", deleted)
	}

	// Anonymous item is gone.
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item", nil, map[string]string{
		"Authorization": "Bearer " + anon.OwnerToken,
	}); r.Code != http.StatusNotFound {
		t.Fatalf("anonymous item after expiry = %d, want 404", r.Code)
	}

	// Account-owned and claimed items stay readable by account, owner link, share link, plan, and dashboard.
	for name, req := range map[string]struct {
		path string
		hdr  map[string]string
	}{
		"owned via account":  {"/api/v1/app/item?item=" + owned.Item.Item.ItemUUID, acctHdr},
		"owned via share":    {"/api/v1/app/item", map[string]string{"Authorization": "Bearer " + owned.ShareToken}},
		"claimed via link":   {"/api/v1/app/item", map[string]string{"Authorization": "Bearer " + claimed.OwnerToken}},
		"plan via account":   {"/api/v1/app/item?item=" + plan.Item.Item.ItemUUID, acctHdr},
		"part via plan":      {"/api/v1/app/item?item=" + owned.Item.Item.ItemUUID + "&via=" + plan.Item.Item.ItemUUID, acctHdr},
		"dash via share":     {"/api/v1/app/item?item=" + owned.Item.Item.ItemUUID, map[string]string{"Authorization": "Bearer " + dash.ShareToken}},
	} {
		if r := doReq(t, h, http.MethodGet, req.path, nil, req.hdr); r.Code != http.StatusOK {
			t.Fatalf("%s after 30 days = %d %s, want 200", name, r.Code, r.Body.String())
		}
	}

	// ListMyItems returns all 4 account items with empty expiresAt.
	listRec := doReq(t, h, http.MethodGet, "/api/v1/app/items", nil, acctHdr)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list my items: %d %s", listRec.Code, listRec.Body.String())
	}
	var list items.ItemListDTO
	_ = json.Unmarshal(listRec.Body.Bytes(), &list)
	if len(list.Items) != 4 {
		t.Fatalf("list my items len = %d, want 4", len(list.Items))
	}
	for _, it := range list.Items {
		if it.ExpiresAt != "" {
			t.Fatalf("listed account item %s expiresAt = %q, want empty string", it.ItemUUID, it.ExpiresAt)
		}
	}

	// Updating settings on an account item keeps expiresAt empty.
	newName := "Still Here"
	patchRec := doReq(t, h, http.MethodPatch, "/api/v1/app/item?item="+owned.Item.Item.ItemUUID, items.UpdateSettingsRequest{
		Name: &newName,
	}, acctHdr)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("patch account item: %d %s", patchRec.Code, patchRec.Body.String())
	}
	var patched items.ItemReadDTO
	_ = json.Unmarshal(patchRec.Body.Bytes(), &patched)
	if patched.Item.ExpiresAt != "" {
		t.Fatalf("patched account item expiresAt = %q, want empty string", patched.Item.ExpiresAt)
	}

	// Explicit delete still removes an account item.
	if r := doReq(t, h, http.MethodDelete, "/api/v1/app/item?item="+owned.Item.Item.ItemUUID, nil, acctHdr); r.Code != http.StatusNoContent {
		t.Fatalf("delete account item: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, h, http.MethodGet, "/api/v1/app/item?item="+owned.Item.Item.ItemUUID, nil, acctHdr); r.Code != http.StatusNotFound {
		t.Fatalf("deleted account item = %d, want 404", r.Code)
	}
}
