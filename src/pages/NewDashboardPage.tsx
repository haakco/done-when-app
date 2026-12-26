import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router";
import { CreateExpiryField } from "../components/ExpiryField";
import { Field } from "../components/Field";
import { WriteError } from "../components/ItemStates";
import { PartialCreateNotice } from "../components/PartialCreateNotice";
import { WithData } from "../components/WithData";
import type { DashboardDraft, DoneWhenData } from "../data";
import { PartialCreateError } from "../data/source";
import { DEFAULT_EXPIRY_SECONDS } from "../lib/expiry";
import { ownerPath } from "../lib/links";

export function NewDashboardPage() {
  return (
    <>
      <h1>New dashboard</h1>
      <p className="lede">Follow counters, project forecasts, models and meetings on one shareable dashboard.</p>
      <WithData>{({ data }) => <DashboardForm data={data} />}</WithData>
    </>
  );
}

function DashboardForm({ data }: { data: DoneWhenData }) {
  const navigate = useNavigate();
  const [links, setLinks] = useState("");
  const [expiry, setExpiry] = useState(DEFAULT_EXPIRY_SECONDS);
  const create = useMutation({
    mutationFn: (draft: DashboardDraft) => data.createDashboard(draft),
    onSuccess: (created) => navigate(ownerPath("dashboard", created.ownerToken)),
  });

  function submitDraft(): void {
    create.mutate({
      entryRefs: links.split(/\s+/).filter((link) => link !== ""),
      expiresAfterSeconds: expiry,
    });
  }

  return (
    <form
      className="form"
      onSubmit={(event) => {
        event.preventDefault();
        submitDraft();
      }}
    >
      <Field label="Links to show (optional)" hint="Paste share links, one per line. You can add more later.">
        {(control) => <textarea {...control} value={links} onChange={(event) => { setLinks(event.target.value); }} />}
      </Field>
      <details className="more">
        <summary>More options: expiry</summary>
        <div className="more__body">
          <CreateExpiryField value={expiry} onChange={setExpiry} />
        </div>
      </details>
      <WriteError error={create.error} />
      <PartialCreateNotice error={create.error} />
      {create.error instanceof PartialCreateError ? null : (
        <div className="button-row">
          <button type="submit" className="button button--primary button--big" disabled={create.isPending}>
            {create.isPending ? "Creating…" : "Create dashboard"}
          </button>
          {create.isError ? (
            <button type="button" className="button" disabled={create.isPending} onClick={submitDraft}>
              Retry
            </button>
          ) : null}
        </div>
      )}
    </form>
  );
}
