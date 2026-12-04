/**
 * Writes the home page's content into dist/index.html, so readers that do not run JavaScript get the
 * page and not an empty shell. Every other route is served the empty app.html. Run by `pnpm build`.
 */
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToString } from "react-dom/server";
import { StaticRouter } from "react-router";
import { App } from "../src/App";

const EMPTY_ROOT = '<div id="root"></div>';
const file = resolve("dist/index.html");
const shell = readFileSync(file, "utf8");
if (!shell.includes(EMPTY_ROOT)) {
  throw new Error(`${file} has no ${EMPTY_ROOT} to fill`);
}

const home = renderToString(
  <QueryClientProvider client={new QueryClient()}>
    <StaticRouter location="/">
      <CustdHostedAppProvider>
        <App />
      </CustdHostedAppProvider>
    </StaticRouter>
  </QueryClientProvider>,
);
writeFileSync(file, shell.replace(EMPTY_ROOT, `<div id="root">${home}</div>`));
