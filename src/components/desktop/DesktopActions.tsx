import { useEffect, useState } from "react";
import type { MeetingHudApiClient } from "../../data/meeting-hud-api";
import { parseMeetingYaml } from "../../lib/meeting-hud-core";
import { ActionsListModal } from "./ActionsListModal";
import {
  machineActionToSpec,
  normalizeDesktopError,
  type ActionSource,
  type ActionsInventory,
  type DesktopBridge,
} from "./desktop-bridge";

async function loadActionSources(
  client: MeetingHudApiClient,
  typeIds: readonly string[],
): Promise<readonly ActionSource[]> {
  const loaded = await Promise.allSettled(typeIds.map((id) => client.getMeetingType(id)));
  return loaded.flatMap((result) => {
    if (result.status !== "fulfilled") return [];
    const { id, title, yamlContent } = result.value.type;
    const parsed = parseMeetingYaml(yamlContent);
    if (!parsed.ok) return [];
    return parsed.template.sections.flatMap((section) =>
      section.machineAction
        ? [
            {
              typeId: id,
              typeTitle: title,
              sectionSlug: section.slug,
              sectionTitle: section.title,
              spec: machineActionToSpec(section.machineAction),
            },
          ]
        : [],
    );
  });
}

export interface DesktopActionsProps {
  readonly bridge: DesktopBridge;
  readonly client: MeetingHudApiClient;
  readonly typeIds: readonly string[];
  readonly onClose: () => void;
}

/** The Actions screen: every action button in the library and the rules saved for them. */
export function DesktopActions({ bridge, client, typeIds, onClose }: DesktopActionsProps) {
  const [sources, setSources] = useState<readonly ActionSource[] | null>(null);
  const [inventory, setInventory] = useState<ActionsInventory | null>(null);
  const [changes, setChanges] = useState(0);
  const [onlyWillAsk, setOnlyWillAsk] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let active = true;
    void loadActionSources(client, typeIds).then((next) => {
      if (active) setSources(next);
    });
    return () => {
      active = false;
    };
  }, [client, typeIds]);

  useEffect(() => {
    if (!sources) return undefined;
    let active = true;
    bridge
      .getActionsInventory(sources, onlyWillAsk)
      .then((next) => {
        if (active) setInventory(next);
      })
      .catch((err: unknown) => {
        if (active) setError(normalizeDesktopError(err).message);
      });
    return () => {
      active = false;
    };
  }, [bridge, changes, onlyWillAsk, sources]);

  function change(task: () => Promise<void>): void {
    setError(null);
    task()
      .catch((err: unknown) => {
        setError(normalizeDesktopError(err).message);
      })
      .finally(() => {
        setChanges((prev) => prev + 1);
      });
  }

  return (
    <>
      {!inventory && error ? (
        <p className="desktop-library-error" role="alert">
          {error}
        </p>
      ) : null}
      {inventory ? (
        <ActionsListModal
          inventory={inventory}
          error={error}
          onlyWillAsk={onlyWillAsk}
          onToggleOnlyWillAsk={setOnlyWillAsk}
          onAllow={(items) => {
            change(async () => {
              for (const item of items) await bridge.approveAction(item.spec);
            });
          }}
          onBlockItem={(item) => {
            change(() => bridge.blockAction(item.spec));
          }}
          onDeleteRule={(ruleId) => {
            change(() => bridge.deleteActionRule(ruleId));
          }}
          onSetAllowEverything={(enabled) => {
            change(() => bridge.setAllowEverything(enabled));
          }}
          onClose={onClose}
        />
      ) : null}
    </>
  );
}
