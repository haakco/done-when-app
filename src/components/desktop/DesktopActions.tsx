import { useState } from "react";
import { ActionsListModal } from "./ActionsListModal";
import type {
  ActionInventorySource,
  ActionRuleStore,
  ActionsInventory,
  DesktopBridge,
} from "./desktop-bridge";

interface LoadedActions {
  readonly sources: readonly ActionInventorySource[];
  readonly store: ActionRuleStore;
  readonly inventory: ActionsInventory;
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "Could not update the saved rules.";
}

/** The "Actions…" button and its list of every action button in the user's meeting types. */
export function DesktopActions({
  bridge,
  loadSources,
}: {
  readonly bridge: DesktopBridge;
  readonly loadSources: () => Promise<readonly ActionInventorySource[]>;
}) {
  const [open, setOpen] = useState(false);
  const [actions, setActions] = useState<LoadedActions | null>(null);
  const [onlyWillAsk, setOnlyWillAsk] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function load(): Promise<void> {
    setOpen(true);
    setError(null);
    try {
      const [store, sources] = await Promise.all([bridge.getActionStore(), loadSources()]);
      setActions({ sources, store, inventory: await bridge.getActionsInventory(sources) });
    } catch (err) {
      setError(messageOf(err));
    }
  }

  async function update(change: Promise<ActionRuleStore>): Promise<void> {
    if (!actions) return;
    setError(null);
    try {
      const store = await change;
      const inventory = await bridge.getActionsInventory(actions.sources);
      setActions({ ...actions, store, inventory });
    } catch (err) {
      setError(messageOf(err));
    }
  }

  return (
    <>
      <button
        type="button"
        className="desktop-btn"
        onClick={() => {
          void load();
        }}
      >
        Actions…
      </button>
      <ActionsListModal
        open={open}
        inventory={actions?.inventory ?? null}
        store={actions?.store ?? null}
        error={error}
        onlyWillAsk={onlyWillAsk}
        onToggleOnlyWillAsk={setOnlyWillAsk}
        onSetDecision={(items, effect) => {
          void update(bridge.setActionDecisions(items.map((item) => item.spec), effect));
        }}
        onDeleteRule={(ruleId) => {
          void update(bridge.deleteActionRule(ruleId));
        }}
        onSetAllowEverything={(enabled) => {
          void update(bridge.setAllowEverything(enabled));
        }}
        onClose={() => {
          setOpen(false);
        }}
      />
    </>
  );
}
