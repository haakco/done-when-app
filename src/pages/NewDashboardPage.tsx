import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { CopyButton } from "../components/CopyButton";
import { ExpiryField } from "../components/ExpiryField";
import { Field } from "../components/Field";
import { WriteError } from "../components/ItemStates";
import { WithData } from "../components/WithData";
import type { DashboardDraft, DoneWhenData } from "../data";
import { PartialCreateError } from "../data/source";
import { DEFAULT_EXPIRY_SECONDS } from "../lib/expiry";
import { absoluteUrl, ownerPath } from "../lib/links";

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
  const partialCreated =
    create.error instanceof PartialCreateError ? create.error.created : null;
  const savedOwnerPath = partialCreated
    ? ownerPath(partialCreated.kind, partialCreated.ownerToken)
    : null;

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
          <ExpiryField value={expiry} onChange={setExpiry} />
        </div>
      </details>
      <WriteError error={create.error} />
      {savedOwnerPath ? (
        <div className="notice notice--warn" role="status">
          <p>Your dashboard was created and its owner link was saved on this device.</p>
          <div className="button-row">
            <Link className="button button--primary" to={savedOwnerPath}>
              Open created dashboard
            </Link>
            <CopyButton text={absoluteUrl(savedOwnerPath)} label="Copy owner link" />
          </div>
        </div>
      ) : null}
      <div className="button-row">
        <button type="submit" className="button button--primary button--big" disabled={create.isPending}>
          {create.isPending ? "Creating…" : "Create dashboard"}
        </button>
        {create.isError && !savedOwnerPath ? (
          <button type="button" className="button" disabled={create.isPending} onClick={submitDraft}>
            Retry
          </button>
        ) : null}
      </div>
    </form>
  );
}
