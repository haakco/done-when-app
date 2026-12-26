import { useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { QuickCreateMeetingForm } from "../components/hud/QuickCreateMeetingForm";
import { WithMeetingClient } from "../components/hud/use-meeting-session-client";
import {
  createClientId,
  getFirstCheckablePath,
} from "../components/hud/hud-helpers";
import {
  MeetingHudApiClient,
  getOrMintOwnerToken,
} from "../data/meeting-hud-api";
import {
  SAMPLE_MEETING_EXAMPLE_PARAM,
  SAMPLE_MEETING_TITLE,
  sampleMeetingAgenda,
} from "../data/meeting-example";
import {
  buildQuickMeetingYaml,
  parseMeetingYaml,
  type QuickMeetingBlock,
} from "../lib/meeting-hud-core";
import "../styles/meeting-paper.css";

export interface NewMeetingPageProps {
  readonly client?: MeetingHudApiClient;
}

function NewMeetingPageContent({
  client,
}: {
  readonly client: MeetingHudApiClient;
}) {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const isSample = params.get("example") === SAMPLE_MEETING_EXAMPLE_PARAM;

  const [submitError, setSubmitError] = useState<string | null>(null);
  const [isSubmitting, setIsSubmitting] = useState(false);

  async function handleCreateAndStart(
    trimmedTitle: string,
    cleanBlocks: readonly QuickMeetingBlock[],
  ): Promise<void> {
    setSubmitError(null);
    const durationMinutes = cleanBlocks.reduce((sum, b) => sum + b.minutes, 0);
    const yamlContent = buildQuickMeetingYaml(trimmedTitle, cleanBlocks);
    const parsed = parseMeetingYaml(yamlContent);
    if (!parsed.ok) {
      const first = parsed.errors[0];
      setSubmitError(
        first
          ? `Line ${first.line}, column ${first.column}: ${first.message}`
          : "Could not build meeting template.",
      );
      return;
    }

    setIsSubmitting(true);
    try {
      if (!client.hasBearerAuth()) {
        await getOrMintOwnerToken(client);
      }
      const typeId = createClientId();
      await client.saveMeetingType(typeId, {
        title: trimmedTitle,
        yamlContent,
      });

      const runId = createClientId();
      const startedAt = client.serverNow().toISOString();
      const initialPath =
        getFirstCheckablePath(parsed.template) ?? "agenda/section";

      await client.createRun({
        id: runId,
        templateId: typeId,
        templateHash: parsed.contentHash,
        resolvedTemplateYaml: yamlContent,
        startedAt,
        durationMinutes: durationMinutes > 0 ? durationMinutes : 15,
        initialEventId: createClientId(),
        initialPath,
        initialTimestamp: startedAt,
      });

      await navigate(`/meet/run/${encodeURIComponent(runId)}`);
    } catch (err) {
      setSubmitError(
        err instanceof Error ? err.message : "Could not start the meeting.",
      );
      setIsSubmitting(false);
    }
  }

  return (
    <div className="meeting-paper">
      <header className="meeting-paper__header">
        <div>
          <h1>New meeting</h1>
          <p className="meeting-paper__subtitle">
            Plan timed blocks and launch straight into the Meeting HUD.
          </p>
        </div>
        <div className="button-row">
          <Link className="button button--quiet" to="/examples/meeting">
            See example
          </Link>
          <Link className="button button--quiet" to="/meet">
            Meeting library
          </Link>
        </div>
      </header>

      <section className="meeting-card" aria-labelledby="quick-start-heading">
        <h2 id="quick-start-heading">Quick-start agenda</h2>
        <QuickCreateMeetingForm
          initialTitle={isSample ? SAMPLE_MEETING_TITLE : ""}
          {...(isSample ? { initialBlocks: sampleMeetingAgenda } : {})}
          submitLabel={() => "Create meeting"}
          submittingLabel="Starting…"
          bigSubmitButton
          isSubmitting={isSubmitting}
          error={submitError}
          onSubmit={handleCreateAndStart}
        />
      </section>
    </div>
  );
}

export function NewMeetingPage({ client: providedClient }: NewMeetingPageProps = {}) {
  return (
    <WithMeetingClient client={providedClient}>
      {(client) => <NewMeetingPageContent client={client} />}
    </WithMeetingClient>
  );
}

export default NewMeetingPage;
