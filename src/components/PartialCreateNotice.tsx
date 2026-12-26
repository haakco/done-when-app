import { Link } from "react-router";
import { PartialCreateError } from "../data/source";
import { absoluteUrl, ownerPath } from "../lib/links";
import { CopyButton } from "./CopyButton";

/** The item exists although a later step failed: open it rather than create it again. */
export function PartialCreateNotice({ error }: { error: Error | null }) {
  if (!(error instanceof PartialCreateError)) return null;
  const { kind, ownerToken } = error.created;
  const path = ownerPath(kind, ownerToken);
  return (
    <div className="notice notice--warn" role="status">
      <p>Your {kind} was created and its owner link was saved on this device.</p>
      <div className="button-row">
        <Link className="button button--primary" to={path}>
          Open created {kind}
        </Link>
        <CopyButton text={absoluteUrl(path)} label="Copy owner link" />
      </div>
    </div>
  );
}
