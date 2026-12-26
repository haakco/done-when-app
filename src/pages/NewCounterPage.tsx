import { useMemo, useState } from "react";
import { Link } from "react-router";
import { CopyButton } from "../components/CopyButton";
import { CounterForm } from "../components/CounterForm";
import { WithData } from "../components/WithData";
import type { CreatedItem, DoneWhenData } from "../data";
import { PartialCreateError } from "../data/source";
import { absoluteUrl, ownerPath } from "../lib/links";

function NewCounterContent({ data }: { data: DoneWhenData }) {
  const [partialCreated, setPartialCreated] = useState<CreatedItem | null>(null);

  const wrappedData = useMemo<DoneWhenData>(
    () => ({
      ...data,
      async createCounter(draft, forecast) {
        setPartialCreated(null);
        try {
          return await data.createCounter(draft, forecast);
        } catch (err) {
          if (err instanceof PartialCreateError) {
            setPartialCreated(err.created);
          }
          throw err;
        }
      },
    }),
    [data],
  );

  const savedOwnerPath = partialCreated
    ? ownerPath(partialCreated.kind, partialCreated.ownerToken)
    : null;

  return (
    <>
      <CounterForm data={wrappedData} moreOpen />
      {savedOwnerPath ? (
        <div className="notice notice--warn section" role="status">
          <p>Your counter was created and its owner link was saved on this device.</p>
          <div className="button-row">
            <Link className="button button--primary" to={savedOwnerPath}>
              Open created counter
            </Link>
            <CopyButton text={absoluteUrl(savedOwnerPath)} label="Copy owner link" />
          </div>
        </div>
      ) : null}
    </>
  );
}

export function NewCounterPage() {
  return (
    <>
      <h1>New counter</h1>
      <p className="lede">Count your way to a target and see when you will get there.</p>
      <WithData>{({ data }) => <NewCounterContent data={data} />}</WithData>
    </>
  );
}
