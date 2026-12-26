import { useSyncExternalStore } from "react";
import { CopyButton } from "../components/CopyButton";
import { defaultItemsApiBaseUrl } from "../data";

type Example = { title: string; note: string; code: (api: string) => string };

const authHeader = (token: string) => `  -H "Authorization: Bearer $${token}"`;

const EXAMPLES: Example[] = [
  {
    title: "Create a counter",
    note: "Answers with ownerToken and shareToken, each shown once. Keep them: owner changes, share only reads.",
    code: (api) => `curl -X POST "${api}/api/v1/app/items" \\
  -H 'Content-Type: application/json' \\
  -d '{"kind":"measurement_project","idleExpirySeconds":604800,
       "measurementProject":{"kind":"deadline_forecast","name":"Pages written",
         "series":[{"seriesCode":"value","name":"pages","unitSlug":"unitless","completionDirection":"increase","source":"manual"}],
         "target":{"targetCode":"done","name":"Pages written","targetValue":300,"state":"active"}}}'`,
  },
  {
    title: "Add measurements",
    note: "Up to 1000 rows. Check each result's success.",
    code: (api) => `curl -X POST "${api}/api/v1/app/item/measurements" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' \\
  -d '{"rows":[{"observedAt":"2026-11-17T09:00:00Z","value":42}]}'`,
  },
  {
    title: "Import a CSV",
    note: "Two columns per row: ISO timestamp, value.",
    code: (api) => `curl -X POST "${api}/api/v1/app/item/measurements/csv" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' \\
  -d '{"csv":"2026-11-16T09:00:00Z,30\\n2026-11-17T09:00:00Z,42"}'`,
  },
  {
    title: "Run the forecast",
    note: "method is bayesian_linear_regression or seasonal_7_day; forecastFrom leaves out earlier points.",
    code: (api) => `curl -X POST "${api}/api/v1/app/forecast/runs" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' \\
  -d '{"method":"bayesian_linear_regression"}'`,
  },
  {
    title: "Read the item and its forecast with a share link",
    note: "Send If-None-Match with the last ETag to get a cheap 304 when nothing changed. With no forecast yet, the answer is an empty 204.",
    code: (api) => `curl "${api}/api/v1/app/item" \\
${authHeader("SHARE_TOKEN")}

curl "${api}/api/v1/app/forecast/latest" \\
${authHeader("SHARE_TOKEN")}`,
  },
  {
    title: "Add a project estimate",
    note: "Dated low and high 90% estimates; the item read shows the chance by the delivery target.",
    code: (api) => `curl -X POST "${api}/api/v1/app/item/estimates" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' \\
  -d '{"lowDate":"2027-01-02T00:00:00Z","highDate":"2027-01-28T00:00:00Z","note":"Worktop template done"}'`,
  },
  {
    title: "Add an item to a dashboard",
    note: "token is the other item's share token.",
    code: (api) => `curl -X POST "${api}/api/v1/app/item/entries" \\
${authHeader("DASHBOARD_OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' \\
  -d '{"token":"'"$SHARE_TOKEN"'"}'`,
  },
  {
    title: "Get alerts on a webhook",
    note: "Answers with a signing secret, shown once, for the X-Custd-Signature header.",
    code: (api) => `curl -X POST "${api}/api/v1/app/item/alerts/rules" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' -d '{"type":"target_reached"}'

curl -X POST "${api}/api/v1/app/item/alerts/webhooks" \\
${authHeader("OWNER_TOKEN")} \\
  -H 'Content-Type: application/json' -d '{"endpoint":"https://example.com/hook"}'`,
  },
];

const noopSubscribe = () => () => {};
const getClientOrigin = () => window.location.origin;
const getServerOrigin = () => "$DONE_WHEN_API";

export function ApiPage() {
  const configured = defaultItemsApiBaseUrl();
  const origin = useSyncExternalStore(noopSubscribe, getClientOrigin, getServerOrigin);
  const api = configured || origin;
  return (
    <>
      <h1>API</h1>
      <p className="lede">Everything Done When does works from a script, with the same owner and share links.</p>
      <p>
        Calls go straight to Done When&apos;s own <code>/api/v1/app/*</code> endpoints with no site key required. Send a link token as a
        bearer token, and keep tokens in environment variables (<code>OWNER_TOKEN</code>, <code>SHARE_TOKEN</code>) rather than typing them
        into commands.
      </p>
      {EXAMPLES.map((example) => {
        const code = example.code(api);
        return (
          <section key={example.title} className="section">
            <h2>{example.title}</h2>
            <p className="small muted">{example.note}</p>
            <pre className="code">
              <code>{code}</code>
            </pre>
            <CopyButton label={`Copy: ${example.title}`} text={code} showText={false} />
          </section>
        );
      })}
    </>
  );
}
