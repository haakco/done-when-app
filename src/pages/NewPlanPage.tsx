import { useMutation } from "@tanstack/react-query";
import { useState, useSyncExternalStore } from "react";
import { useNavigate } from "react-router";
import { Field } from "../components/Field";
import { WriteError } from "../components/ItemStates";
import { WithData } from "../components/WithData";
import type { DoneWhenData } from "../data";
import { hostStorage } from "../lib/app-host";
import { ownerPath } from "../lib/links";

const NEW_PLAN_DRAFT_KEY = "done-when:draft:new-plan";

function readPlanDraft(): string {
  if (typeof window === "undefined") return "";
  try {
    return hostStorage(window.sessionStorage).getItem(NEW_PLAN_DRAFT_KEY) ?? "";
  } catch {
    return "";
  }
}

function savePlanDraft(value: string): void {
  if (typeof window === "undefined") return;
  try {
    const storage = hostStorage(window.sessionStorage);
    if (value) storage.setItem(NEW_PLAN_DRAFT_KEY, value);
    else storage.removeItem(NEW_PLAN_DRAFT_KEY);
  } catch {
    // Storage unavailable; keep draft in memory.
  }
}

export function NewPlanPage() {
  return (
    <>
      <h1>New plan</h1>
      <p className="lede">Connect the work that needs to finish and forecast when it will all be done.</p>
      <WithData>{({ data }) => <PlanForm data={data} />}</WithData>
    </>
  );
}

const emptySubscribe = () => () => {};

function PlanForm({ data }: { data: DoneWhenData }) {
  const navigate = useNavigate();
  const storedDraft = useSyncExternalStore(emptySubscribe, readPlanDraft, () => "");
  const [editedName, setEditedName] = useState<string | null>(null);
  const name = editedName ?? storedDraft;
  const create = useMutation({
    mutationFn: () => data.createPlan(name.trim()),
    onSuccess: (created) => {
      savePlanDraft("");
      setEditedName("");
      return navigate(ownerPath("plan", created.ownerToken));
    },
  });
  return (
    <form className="form" onSubmit={(event) => { event.preventDefault(); create.mutate(); }}>
      <Field label="Plan name">
        {(control) => (
          <input
            {...control}
            required
            maxLength={255}
            value={name}
            onChange={(event) => {
              const next = event.target.value;
              setEditedName(next);
              savePlanDraft(next);
            }}
          />
        )}
      </Field>
      <WriteError error={create.error} />
      <div className="button-row">
        <button type="submit" className="button button--primary" disabled={create.isPending || !name.trim()}>
          {create.isPending ? "Creating…" : "Create plan"}
        </button>
        {create.isError && name.trim() ? (
          <button type="button" className="button" disabled={create.isPending} onClick={() => { create.mutate(); }}>
            Retry
          </button>
        ) : null}
      </div>
    </form>
  );
}
