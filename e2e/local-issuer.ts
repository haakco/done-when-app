/**
 * A sign-in issuer for real-server tests only: `node e2e/local-issuer.ts`. Its signing key exists
 * only while it runs. Like Custd's, its access tokens carry no contact details; the email address
 * is on `/userinfo`.
 */
import { generateKeyPairSync, sign } from "node:crypto";
import { createServer } from "node:http";

const port = Number(process.env.LOCAL_ISSUER_PORT ?? 4180);
const issuer = `http://127.0.0.1:${port}`;
const environment = process.env.CUSTD_ENVIRONMENT_ID ?? "e2e";
const { publicKey, privateKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
const key = { ...publicKey.export({ format: "jwk" }), kid: "e2e", use: "sig", alg: "RS256" };

const encode = (value: object): string => Buffer.from(JSON.stringify(value)).toString("base64url");

function accessToken(user: string): string {
  const now = Math.floor(Date.now() / 1000);
  const claims = {
    iss: issuer,
    sub: user,
    aud: ["app"],
    exp: now + 3600,
    nbf: now - 5,
    iat: now,
    auth_time: now,
    ext: {
      environment_id: environment,
      organisation_id: "e2e",
      principal_kind: "application",
      application_principal_id: user,
      token_purpose: "application_access",
      groups: [`custd-group-${environment}-app`],
    },
  };
  const unsigned = `${encode({ alg: "RS256", kid: key.kid, typ: "JWT" })}.${encode(claims)}`;
  return `${unsigned}.${sign("sha256", Buffer.from(unsigned), privateKey).toString("base64url")}`;
}

/** The user a token was issued to. This process issued it, so its own server has checked it already. */
function userOf(authorization: string | undefined): string | null {
  const claims = authorization?.replace(/^Bearer /, "").split(".")[1];
  if (!claims) return null;
  return (JSON.parse(Buffer.from(claims, "base64url").toString()) as { sub: string }).sub;
}

createServer((request, response) => {
  const url = new URL(request.url ?? "/", issuer);
  const answer = (status: number, body: object): void => {
    response.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body));
  };
  const user = url.searchParams.get("user");
  if (url.pathname === "/jwks") answer(200, { keys: [key] });
  else if (url.pathname === "/token" && user) answer(200, { accessToken: accessToken(user) });
  else if (url.pathname === "/userinfo") {
    const sub = userOf(request.headers.authorization);
    if (sub === null) answer(401, { error: "invalid_token" });
    else answer(200, { sub, email: `${sub}@example.com`, email_verified: !sub.startsWith("unverified") });
  } else answer(404, { error: "not_found" });
}).listen(port, "127.0.0.1");
