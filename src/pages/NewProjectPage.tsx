import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { CopyButton } from "../components/CopyButton";
import { ExpiryField } from "../components/ExpiryField";
import { Field } from "../components/Field";
import { WriteError } from "../components/ItemStates";
import { WithData } from "../components/WithData";
import type { DoneWhenData, ProjectDraft } from "../data";
import { PartialCreateError } from "../data/source";
import { dateInputToRfc3339 } from "../lib/dates";
import { DEFAULT_EXPIRY_SECONDS } from "../lib/expiry";
import { absoluteUrl, ownerPath } from "../lib/links";

export function NewProjectPage() {
  return (
    <>
      <h1>New project</h1>
      <p className="lede">Write down what done means, say when you promised it, and watch your estimates close in.</p>
      <WithData>{({ data }) => <ProjectForm data={data} />}</WithData>
    </>
  );
}

function ProjectForm({ data }: { data: DoneWhenData }) {
  const navigate = useNavigate();
  const [draft, setDraft] = useState({ name: "", definitionOfDone: "", deliveryTarget: "" });
  const [expiry, setExpiry] = useState(DEFAULT_EXPIRY_SECONDS);
  const create = useMutation({
    mutationFn: (next: ProjectDraft) => data.createProject(next),
    onSuccess: (created) => navigate(ownerPath("project", created.ownerToken)),
  });
  const partialCreated =
    create.error instanceof PartialCreateError ? create.error.created : null;
  const savedOwnerPath = partialCreated
    ? ownerPath(partialCreated.kind, partialCreated.ownerToken)
    : null;

  function submitDraft(): void {
    create.mutate({
      ...draft,
      deliveryTarget: dateInputToRfc3339(draft.deliveryTarget),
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
      <Field label="Project name">
        {(control) => <input {...control} required maxLength={255} value={draft.name} onChange={(event) => { setDraft({ ...draft, name: event.target.value }); }} />}
      </Field>
      <Field label="Done when…" hint="What has to be true for everyone to agree it is finished?">
        {(control) => (
          <textarea {...control} required maxLength={10000} value={draft.definitionOfDone} onChange={(event) => { setDraft({ ...draft, definitionOfDone: event.target.value }); }} />
        )}
      </Field>
      <Field label="Delivery target" hint="The date you have told people.">
        {(control) => <input {...control} type="date" required value={draft.deliveryTarget} onChange={(event) => { setDraft({ ...draft, deliveryTarget: event.target.value }); }} />}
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
          <p>Your project was created and its owner link was saved on this device.</p>
          <div className="button-row">
            <Link className="button button--primary" to={savedOwnerPath}>
              Open created project
            </Link>
            <CopyButton text={absoluteUrl(savedOwnerPath)} label="Copy owner link" />
          </div>
        </div>
      ) : null}
      <div className="button-row">
        <button type="submit" className="button button--primary button--big" disabled={create.isPending}>
          {create.isPending ? "Creating…" : "Create project"}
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
