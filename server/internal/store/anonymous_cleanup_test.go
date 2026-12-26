package store_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/model"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
)

func TestExpireIdleAnonymousMeetingsPreservesActiveAndAccountData(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)
	staleTime := now.Add(-100 * 24 * time.Hour)
	freshTime := now.Add(-2 * 24 * time.Hour)
	cutoff := now.Add(-90 * 24 * time.Hour)

	suffix := uuid.NewString()[:8]
	staleLink := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("stale-link-" + suffix)}
	freshLink := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("fresh-link-" + suffix)}
	staleAccount := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|acct-stale-" + suffix}

	seedOwnerMeeting := func(owner model.Owner, typeID, title, runID string, ts time.Time) {
		t.Helper()
		if _, err := st.SaveMeetingType(ctx, owner, model.MeetingType{
			ID: typeID, Title: title, YAMLContent: "title: " + title + "\n", ContentHash: "h-" + typeID,
		}, ts); err != nil {
			t.Fatalf("save type %s: %v", typeID, err)
		}
		if _, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
			Run: model.MeetingRun{
				ID: runID, TemplateID: typeID, TemplateHash: "h-" + typeID,
				ResolvedTemplateYAML: "title: " + title + "\n",
				StartedAt: ts, DurationMinutes: 15, ChangeSeq: 1,
				CreatedAt: ts, UpdatedAt: ts,
			},
			InitialEvent: model.TimingEvent{
				ID: "init-" + runID, RunID: runID, Seq: 1, Path: "s/a",
				EventType: model.EventActivated, Timestamp: ts, CreatedAt: ts,
			},
		}); err != nil {
			t.Fatalf("create run %s: %v", runID, err)
		}
	}

	seedOwnerMeeting(staleLink, "stale-type-"+suffix, "Old Anonymous", "stale-run-"+suffix, staleTime)
	seedOwnerMeeting(freshLink, "fresh-type-"+suffix, "Fresh Anonymous", "fresh-run-"+suffix, freshTime)
	seedOwnerMeeting(staleAccount, "acct-type-"+suffix, "Old Account Meeting", "acct-run-"+suffix, staleTime)

	res, err := st.ExpireIdleAnonymousMeetings(ctx, cutoff)
	if err != nil {
		t.Fatalf("expire idle anonymous meetings: %v", err)
	}
	if res.DeletedTypes < 1 || res.DeletedRuns < 1 || res.DeletedSessions < 1 {
		t.Fatalf("expected stale anonymous meeting deleted, got %+v", res)
	}

	if _, err := st.GetMeetingType(ctx, staleLink, "stale-type-"+suffix); err == nil {
		t.Fatal("expected stale anonymous meeting type to be deleted")
	}
	if _, err := st.GetRunSnapshot(ctx, staleLink, "stale-run-"+suffix, 0); err == nil {
		t.Fatal("expected stale anonymous meeting run to be deleted")
	}
	if _, err := st.GetMeetingType(ctx, freshLink, "fresh-type-"+suffix); err != nil {
		t.Fatalf("expected fresh anonymous meeting type preserved, got %v", err)
	}
	if _, err := st.GetMeetingType(ctx, staleAccount, "acct-type-"+suffix); err != nil {
		t.Fatalf("expected account meeting type preserved regardless of age, got %v", err)
	}
	if _, err := st.GetRunSnapshot(ctx, staleAccount, "acct-run-"+suffix, 0); err != nil {
		t.Fatalf("expected account meeting run preserved regardless of age, got %v", err)
	}
}

func TestPruneAnonymousMeetingsByTitlePrefixDryRunAndAccountIsolation(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)

	suffix := uuid.NewString()[:8]
	prefix := "Review " + suffix + " "
	targetLink := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("prune-link-" + suffix)}
	otherLink := model.Owner{Kind: model.OwnerKindLink, ID: auth.HashToken("keep-link-" + suffix)}
	samePrefixAcct := model.Owner{Kind: model.OwnerKindAccount, ID: "https://iss|prune-acct-" + suffix}

	seed := func(owner model.Owner, typeID, title, runID string) {
		t.Helper()
		if _, err := st.SaveMeetingType(ctx, owner, model.MeetingType{
			ID: typeID, Title: title, YAMLContent: "title: " + title + "\n", ContentHash: "h-" + typeID,
		}, now); err != nil {
			t.Fatalf("save type %s: %v", typeID, err)
		}
		if _, _, err := st.CreateRun(ctx, owner, service.CreateRunParams{
			Run: model.MeetingRun{
				ID: runID, TemplateID: typeID, TemplateHash: "h-" + typeID,
				ResolvedTemplateYAML: "title: " + title + "\n",
				StartedAt: now, DurationMinutes: 15, ChangeSeq: 1,
				CreatedAt: now, UpdatedAt: now,
			},
			InitialEvent: model.TimingEvent{
				ID: "init-" + runID, RunID: runID, Seq: 1, Path: "s/a",
				EventType: model.EventActivated, Timestamp: now, CreatedAt: now,
			},
		}); err != nil {
			t.Fatalf("create run %s: %v", runID, err)
		}
	}

	seed(targetLink, "rev-type-"+suffix, prefix+"keys", "rev-run-"+suffix)
	seed(otherLink, "keep-type-"+suffix, "Real Weekly Standup "+suffix, "keep-run-"+suffix)
	seed(samePrefixAcct, "acct-rev-"+suffix, prefix+"keys", "acct-run-"+suffix)

	// Reject empty selector (fail-closed).
	if _, err := st.PruneAnonymousMeetings(ctx, now, store.PruneAnonymousMeetingsOptions{}); err == nil {
		t.Fatal("expected error when no prune selector is provided")
	}

	// Dry run reports match without deleting.
	dry, err := st.PruneAnonymousMeetings(ctx, now, store.PruneAnonymousMeetingsOptions{
		TitlePrefix: prefix,
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("dry run prune: %v", err)
	}
	if dry.DeletedTypes != 1 || dry.DeletedRuns != 1 {
		t.Fatalf("expected dry run to report 1 type and 1 run, got %+v", dry)
	}
	if _, err := st.GetMeetingType(ctx, targetLink, "rev-type-"+suffix); err != nil {
		t.Fatalf("dry run must not delete meeting type: %v", err)
	}

	// Live prune deletes only matching anonymous meeting.
	applied, err := st.PruneAnonymousMeetings(ctx, now, store.PruneAnonymousMeetingsOptions{
		TitlePrefix: prefix,
	})
	if err != nil {
		t.Fatalf("live prune: %v", err)
	}
	if applied.DeletedTypes != 1 || applied.DeletedRuns != 1 || applied.DeletedSessions != 1 {
		t.Fatalf("expected 1 type, 1 run, 1 session deleted, got %+v", applied)
	}
	if _, err := st.GetMeetingType(ctx, targetLink, "rev-type-"+suffix); err == nil {
		t.Fatal("expected matched anonymous type deleted")
	}
	if _, err := st.GetRunSnapshot(ctx, targetLink, "rev-run-"+suffix, 0); err == nil {
		t.Fatal("expected matched anonymous run deleted")
	}
	if _, err := st.GetMeetingType(ctx, otherLink, "keep-type-"+suffix); err != nil {
		t.Fatalf("expected unrelated anonymous type preserved: %v", err)
	}
	if _, err := st.GetMeetingType(ctx, samePrefixAcct, "acct-rev-"+suffix); err != nil {
		t.Fatalf("expected account meeting type preserved even with matching title prefix: %v", err)
	}
}
