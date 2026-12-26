import { MeasureNextPanel, ModelCalculator, ModelEditor, QuantityHistogram, SensitivityView } from "@haakco/custd-react";
import { APP_LINK_ROLES, APP_MODEL_FORECAST_FIELDS, APP_MODEL_INPUT_SHAPES, APP_MODEL_QUANTITY_KINDS, APP_MODEL_SOURCE_KINDS, modelRunSummaryCsv, type AppItemRead, type AppModelDecision, type AppModelForecastField, type AppModelQuantityResult, type AppModelRun } from "@haakco/custd-sdk/browser";
import { useMutation } from "@tanstack/react-query";
import { useCallback } from "react";
import { useNavigate } from "react-router";
import { AlertsPanel } from "../components/AlertsPanel";
import { CopyButton } from "../components/CopyButton";
import { DownloadMenu } from "../components/DownloadMenu";
import { Field } from "../components/Field";
import { ImportPanel } from "../components/ImportPanel";
import { ItemHeader } from "../components/ItemHeader";
import { ChangedElsewhere, Loading, ReadOnlyNotice, WriteError } from "../components/ItemStates";
import { LiveLine } from "../components/LiveLine";
import { DeleteItemSection, KeepInMyItems, LinksAndExpiry } from "../components/OwnerSettings";
import type { DoneWhenData, ItemAccess, Model } from "../data";
import { modelOf, useModelRun } from "../data/live";
import { formatDate } from "../lib/dates";
import { modelWorkbook } from "../lib/exports";
import { absoluteUrl, ownerPath, sharePath } from "../lib/links";
import { mergeQuantities, parseQuantityTable } from "../lib/imports";
import { useEditBase } from "../lib/use-edit-base";
import type { Table } from "../lib/table";
import type { ItemViewProps } from "./view-props";

/** Formula quantities are the model's outputs; the rest are inputs. */
export function modelOutputs(model: Model): string[] {
  return (model.version?.quantities ?? []).filter((quantity) => quantity.kind === APP_MODEL_QUANTITY_KINDS.formula).map((quantity) => quantity.name);
}

export function modelInputs(model: Model): string[] {
  return (model.version?.quantities ?? []).filter((quantity) => quantity.kind === APP_MODEL_QUANTITY_KINDS.input).map((quantity) => quantity.name);
}

const forecastFieldLabels: Record<AppModelForecastField, string> = {
  [APP_MODEL_FORECAST_FIELDS.completionDays]: "Days to completion",
  [APP_MODEL_FORECAST_FIELDS.deadlineProbability]: "Chance of meeting the deadline",
  [APP_MODEL_FORECAST_FIELDS.ratePerDay]: "Rate per day",
};

export function ModelView({ data, access, read, live, showOwnerTools, ownerRoute }: ItemViewProps) {
  const model = modelOf(read);
  const run = useModelRun(access);
  const outputs = modelOutputs(model);
  const result = run.status === "ready" ? run.data : null;
  return (
    <article aria-labelledby="item-name" className="item">
      <ItemHeader
        data={data}
        access={access}
        kind="model"
        meta={model}
        title={model.name}
        owner={showOwnerTools}
        actions={(
          <>
            {read.item.role === APP_LINK_ROLES.share && typeof access === "string" ? (
              <CopyButton label="Copy embed link" text={absoluteUrl(`/embed/model/${encodeURIComponent(access)}`)} showText={false} />
            ) : null}
            <DownloadMenu
              name={model.name}
              build={() => modelWorkbook(model, result?.versionNumber === model.latestVersion ? result : null, new Date())}
              {...(result ? { runSummaryCsv: () => modelRunSummaryCsv(result, result.versionNumber === model.latestVersion ? model.version?.quantities : []) } : {})}
            />
          </>
        )}
      >
        <span className="small muted">{model.latestVersion > 0 ? `Version ${model.latestVersion}` : "No quantities yet"}</span>
      </ItemHeader>
      {model.description ? <p className="lede">{model.description}</p> : null}
      {model.queuedRunError ? (
        <p className="notice notice--warn" role="status">
          The last automatic run failed ({model.queuedRunError}). The results below are from the run before it.
        </p>
      ) : null}
      {run.status === "loading" ? <Loading what="results" /> : null}
      {run.status === "error" ? <WriteError error={run.error} /> : null}
      {run.status === "ready" ? <ModelResults model={model} run={run.data} outputs={outputs} /> : null}
      {showOwnerTools && model.latestVersion > 0 ? <RunButton data={data} access={access} outputs={outputs} /> : null}
      <LiveLine freshness={live.freshness} lastUpdatedAt={live.lastUpdatedAt} />
      {model.version && outputs.length > 0 ? (
        <details className="more section">
          <summary>Try other values</summary>
          <div className="more__body">
            <ModelCalculator
              key={model.latestVersion}
              version={model.version}
              inputs={modelInputs(model)}
              outputs={outputs}
              calculate={(request) => data.calculateModel(access, request)}
              {...(result?.versionNumber === model.latestVersion ? { baseline: result } : {})}
            />
          </div>
        </details>
      ) : null}
      {ownerRoute && !showOwnerTools ? <ReadOnlyNotice /> : null}
      {showOwnerTools ? <ModelOwnerTools data={data} access={access} model={model} /> : null}
    </article>
  );
}

export function ModelEmbed({ access, read }: { access: string; read: AppItemRead }) {
  const model = modelOf(read);
  const run = useModelRun(access);
  return (
    <main className="section" aria-labelledby="item-name">
      <h1 id="item-name">{model.name}</h1>
      {run.status === "loading" ? <Loading what="results" /> : null}
      {run.status === "error" ? <WriteError error={run.error} /> : null}
      {run.status === "ready" ? <ModelResults model={model} run={run.data} outputs={modelOutputs(model)} /> : null}
      <a href={sharePath("model", access)} target="_blank" rel="noreferrer">Open in Done When</a>
    </main>
  );
}

function ModelResults({ model, run, outputs }: { model: Model; run: AppModelRun | null; outputs: string[] }) {
  if (run === null) {
    return (
      <section className="summary" aria-label="Summary">
        <p className="summary__headline">No results yet</p>
        <p className="summary__detail">
          {model.latestVersion > 0 ? "Run the model to see the range of each result." : "Add quantities below, then run the model."}
        </p>
      </section>
    );
  }
  const currentVersion = run.versionNumber === model.latestVersion;
  const results = run.quantities.filter((result) => !currentVersion || outputs.length === 0 || outputs.includes(result.name));
  const mainResult = results.find((result) => result.name === run.sensitivityOutput) ?? results[0];
  const units = new Map((currentVersion ? model.version?.quantities ?? [] : []).map((quantity) => [quantity.name, quantity.unit ?? ""]));
  return (
    <>
      <section className="summary" aria-label="Summary">
        <p className="summary__headline">{headline(mainResult, units)}</p>
        {!currentVersion ? <p className="notice notice--warn">These results are from version {run.versionNumber}. The model is now on version {model.latestVersion}.</p> : null}
        <p className="summary__detail small">
          From {run.sampleCount.toLocaleString("en")} simulated trials of version {run.versionNumber}, {formatDate(run.createdAt)}.
        </p>
      </section>
      <div className="chart-grid">
        {results.map((result) => {
          const unit = units.get(result.name);
          return (
            <figure key={result.name} className="chart chart--short" aria-label={`${result.name} range`}>
              <QuantityHistogram result={result} title={result.name} {...(unit ? { unit } : {})} />
            </figure>
          );
        })}
      </div>
      {run.boundInputs.length > 0 ? (
        <details className="more section">
          <summary>Linked inputs used in this run</summary>
          <div className="more__body">
            <dl>
              {run.boundInputs.map((input) => (
                <div key={input.quantity}>
                  <dt>{input.quantity} · {forecastFieldLabels[input.source.field]}</dt>
                  <dd>{input.value?.toLocaleString("en") ?? input.detail ?? "Forecast value unavailable"}</dd>
                  {input.forecastGeneratedAt ? <dd>Forecast from {formatDate(input.forecastGeneratedAt)}</dd> : null}
                  {input.forecastRunUuid ? <dd>Forecast run <code>{input.forecastRunUuid}</code></dd> : null}
                </div>
              ))}
            </dl>
          </div>
        </details>
      ) : null}
      {run.sensitivity ? (
        <details className="more section">
          <summary>What drives the result?</summary>
          <div className="more__body">
            <SensitivityView sensitivity={run.sensitivity} />
          </div>
        </details>
      ) : null}
      {run.information || run.decision ? (
        <details className="more">
          <summary>What to measure next</summary>
          <div className="more__body">
            <MeasureNextPanel information={run.information} {...(run.decision ? { decision: run.decision } : {})} />
          </div>
        </details>
      ) : null}
    </>
  );
}

function headline(result: AppModelQuantityResult | undefined, units: Map<string, string>): string {
  if (!result?.summary) return result?.error ? `${result.name}: not calculated` : "Results";
  const { p5, p50, p95 } = result.summary.percentiles;
  const unit = units.get(result.name) ? ` ${units.get(result.name) ?? ""}` : "";
  const number = (value: number) => value.toLocaleString("en", { maximumSignificantDigits: 3 });
  return `${result.name}: about ${number(p50)}${unit} (90%: ${number(p5)} – ${number(p95)})`;
}

function RunButton({ data, access, outputs }: { data: DoneWhenData; access: ItemAccess; outputs: string[] }) {
  const run = useMutation({
    mutationFn: (decision: AppModelDecision | undefined) => data.runModel(access, {
      ...(outputs[0] ? { sensitivityOutput: decision?.output ?? outputs[0] } : {}),
      ...(decision ? { decision } : {}),
    }),
  });
  return (
    <section className="section">
      <button type="button" className="button button--primary" disabled={run.isPending} onClick={() => { run.mutate(undefined); }}>
        {run.isPending ? "Running…" : "Run model"}
      </button>
      {outputs.length > 0 ? (
        <details className="more">
          <summary>Run with a decision</summary>
          <form className="more__body" onSubmit={(event) => {
            event.preventDefault();
            const fields = new FormData(event.currentTarget);
            const output = outputs.find((name) => name === fields.get("output"));
            const threshold = fields.get("threshold");
            const valuePerUnit = fields.get("value");
            if (output && typeof threshold === "string" && typeof valuePerUnit === "string") {
              run.mutate({ output, threshold: Number(threshold), valuePerUnit: Number(valuePerUnit) });
            }
          }}>
            <Field label="Decision output">
              {(control) => <select {...control} name="output">{outputs.map((output) => <option key={output}>{output}</option>)}</select>}
            </Field>
            <Field label="Decision threshold" hint="Acting pays off when this result is above the threshold.">
              {(control) => <input {...control} name="threshold" type="number" step="any" required />}
            </Field>
            <Field label="Value per unit" hint="How much one unit above the threshold is worth.">
              {(control) => <input {...control} name="value" type="number" step="any" min="0" required defaultValue="1" />}
            </Field>
            <button type="submit" className="button" disabled={run.isPending}>Run decision analysis</button>
          </form>
        </details>
      ) : null}
      <WriteError error={run.error} />
    </section>
  );
}

function ModelOwnerTools({ data, access, model }: { data: DoneWhenData; access: ItemAccess; model: Model }) {
  const navigate = useNavigate();
  const copy = useMutation({
    mutationFn: () => data.copyModel(access),
    onSuccess: (created) => { void navigate(ownerPath("model", created.ownerToken)); },
  });
  return (
    <section className="section owner-tools" aria-labelledby="owner-heading">
      <h2 id="owner-heading">Owner tools</h2>
      <details className="more" open={model.latestVersion === 0}>
        <summary>Edit quantities</summary>
        <div className="more__body">
          <p className="small muted"><a href="/help/forecasting#models">Choose input types and range shapes</a>.</p>
          <GuardedModelEditor data={data} access={access} model={model} />
        </div>
      </details>
      {modelInputs(model).length > 0 ? <CounterBinding data={data} access={access} model={model} /> : null}
      {model.version ? (
        <div className="button-row">
          <button type="button" className="button" disabled={copy.isPending} onClick={() => { copy.mutate(); }}>
            {copy.isPending ? "Copying…" : "Copy model"}
          </button>
          <WriteError error={copy.error} />
        </div>
      ) : null}
      <details className="more">
        <summary>Import quantities</summary>
        <div className="more__body">
          <QuantityImport data={data} access={access} model={model} />
        </div>
      </details>
      {model.version ? (
        <details className="more">
          <summary>Alerts</summary>
          <div className="more__body">
            <AlertsPanel data={data} access={access} kind="model" modelOutputs={model.version.quantities.map(({ name }) => name)} />
          </div>
        </details>
      ) : null}
      <details className="more">
        <summary>Links, expiry and my items</summary>
        <div className="more__body">
          <KeepInMyItems data={data} access={access} kind="model" meta={model} />
          <LinksAndExpiry data={data} access={access} kind="model" meta={model} />
          <DeleteItemSection data={data} access={access} kind="model" itemUuid={model.itemUuid} itemName={model.name} />
        </div>
      </details>
    </section>
  );
}

function GuardedModelEditor({ data, access, model }: { data: DoneWhenData; access: ItemAccess; model: Model }) {
  const { base, hold, release } = useEditBase(model);
  return (
    <div
      onChange={hold}
      onClickCapture={(event) => {
        // Adding and removing rows changes no field, so it is seen as a press of those buttons.
        if (event.target instanceof Element && event.target.closest("button[type=button]")) hold();
      }}
    >
      <ModelEditor
        key={base.latestVersion}
        quantities={base.version?.quantities ?? []}
        onSave={async (request) => {
          await data.saveModelVersion(access, { ...request, expectedVersion: base.latestVersion });
          release();
        }}
      />
      {base.latestVersion !== model.latestVersion ? <ChangedElsewhere what="model" onLoadLatest={release} /> : null}
    </div>
  );
}

function CounterBinding({ data, access, model }: { data: DoneWhenData; access: ItemAccess; model: Model }) {
  const save = useMutation({
    mutationFn: async ({ name, link, field }: { name: string; link: string; field: AppModelForecastField; form: HTMLFormElement }) => {
      const { projectUuid, token } = await data.readCounterForecastSource(link);
      const quantities = (model.version?.quantities ?? []).map((quantity) =>
        quantity.name === name && quantity.kind === APP_MODEL_QUANTITY_KINDS.input
          ? {
            ...quantity,
            input: {
              shape: APP_MODEL_INPUT_SHAPES.bound,
              source: { kind: APP_MODEL_SOURCE_KINDS.counterForecast, projectUuid, field },
            },
          }
          : quantity,
      );
      await data.saveModelVersion(access, { quantities, counterLinks: [token], expectedVersion: model.latestVersion });
    },
    onSuccess: (_saved, { form }) => { form.reset(); },
  });

  return (
    <details className="more">
      <summary>Link a counter forecast</summary>
      <form className="more__body" onSubmit={(event) => {
        event.preventDefault();
        const fields = new FormData(event.currentTarget);
        const field = Object.values(APP_MODEL_FORECAST_FIELDS).find((value) => value === fields.get("field"));
        const name = fields.get("quantity");
        const link = fields.get("link");
        if (field && typeof name === "string" && typeof link === "string") save.mutate({ name, link, field, form: event.currentTarget });
      }}>
        <p className="small muted"><a href="/help/forecasting#models">Understand linked forecast values</a>.</p>
        <label className="field">
          Input quantity
          <select name="quantity">{modelInputs(model).map((name) => <option key={name}>{name}</option>)}</select>
        </label>
        <label className="field">
          Counter link
          <input name="link" required autoComplete="off" />
        </label>
        <label className="field">
          Forecast value
          <select name="field">
            {Object.values(APP_MODEL_FORECAST_FIELDS).map((field) => <option key={field} value={field}>{forecastFieldLabels[field]}</option>)}
          </select>
        </label>
        <button type="submit" className="button" disabled={save.isPending}>
          {save.isPending ? "Saving…" : "Save linked input"}
        </button>
        <WriteError error={save.error} />
      </form>
    </details>
  );
}

function QuantityImport({ data, access, model }: { data: DoneWhenData; access: ItemAccess; model: Model }) {
  const existing = model.version?.quantities;
  const parse = useCallback((table: Table) => parseQuantityTable(table, existing ?? []), [existing]);
  return (
    <ImportPanel
      what="quantities"
      hint="Columns: name, value, unit and description. Value is a number, 5 to 10, 3 of 10 or =formula. Rows replace quantities with the same name and add the rest, as a new version."
      placeholder={"name,value,unit,description\nhours,5 to 10,h,\nrate,40,$/h,\ntotal,=hours * rate,$,"}
      parse={parse}
      onImport={async (quantities) => {
        await data.saveModelVersion(access, { quantities: mergeQuantities(existing ?? [], quantities), note: `Imported ${quantities.length} quantities`, expectedVersion: model.latestVersion });
        return { landed: quantities.length, refused: 0, failure: null };
      }}
    />
  );
}
