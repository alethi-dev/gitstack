// Merge-strategy models and picker UI shared by the native Land flow and the
// PR-synced Merge flow: the strategy catalogs and the radio-group picker
// components. Loaded lazily with the confirm steps; the defaults the panel
// needs at mount live in landDefaults.ts.
import { For, Show } from "solid-js";

export { defaultLandMergeKind, defaultLandMessage, type LandMergeKind } from "./landDefaults";

export interface MergeStrategy {
  value: string;
  label: string;
  description: string;
}

export function landStrategies(base: string): MergeStrategy[] {
  return [
    {
      value: "squash",
      label: "Squash and merge",
      description: `Each review lands as one commit on ${base}`,
    },
    {
      value: "rebase",
      label: "Rebase and merge",
      description: `Each commit lands on ${base} as it is`,
    },
  ];
}

// GitHub wire values → reviewer-facing labels. GitStack merges a PR by squash
// or rebase only (history stays linear), so the server never offers GitHub's
// merge commit. Unknown values fall back to the raw value as its label.
export function prMergeStrategies(methods: string[], base: string): MergeStrategy[] {
  const known: Record<string, MergeStrategy> = {
    squash: {
      value: "squash",
      label: "Squash and merge",
      description: `Combine all commits into one commit on ${base}`,
    },
    rebase: {
      value: "rebase",
      label: "Rebase and merge",
      description: `Replay each commit onto ${base} with no merge commit or message`,
    },
  };
  return methods.map((m) => known[m] ?? { value: m, label: m, description: "" });
}

function StrategyText(props: { option: MergeStrategy }) {
  return (
    <span class="action-panel-strategy-text">
      <span class="action-panel-strategy-label">{props.option.label}</span>
      <Show when={props.option.description}>
        <span class="action-panel-strategy-desc">{props.option.description}</span>
      </Show>
    </span>
  );
}

// The repo allows exactly one method: show it as a static card (no radio) so
// the flow still reads strategy → message → confirm.
export function SingleStrategyNote(props: { option: MergeStrategy }) {
  return (
    <div class="action-panel-strategy is-static">
      <StrategyText option={props.option} />
    </div>
  );
}

// One option per row: a visible radio dot plus label and one-line description,
// so the choice reads as a toggle rather than a row of action buttons.
export function MergeStrategyPicker(props: {
  name: string;
  ariaLabel: string;
  options: MergeStrategy[];
  selected: string;
  disabled: boolean;
  onSelect: (value: string) => void;
}) {
  return (
    <div class="action-panel-strategies" role="radiogroup" aria-label={props.ariaLabel}>
      <For each={props.options}>
        {(opt) => (
          <label
            class="action-panel-strategy"
            classList={{ "is-selected": props.selected === opt.value }}
          >
            <input
              type="radio"
              name={props.name}
              value={opt.value}
              checked={props.selected === opt.value}
              disabled={props.disabled}
              onChange={() => props.onSelect(opt.value)}
            />
            <span class="action-panel-strategy-control" aria-hidden="true"></span>
            <StrategyText option={opt} />
          </label>
        )}
      </For>
    </div>
  );
}
