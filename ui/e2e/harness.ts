import { expect, type APIRequestContext, type BrowserContext } from "@playwright/test";

// Client addresses. Every e2e browser connects from 127.0.0.1, and the
// auth tier's rate limits are per client IP, so specs that sign in a lot
// would spend one another's budget (main's e2e once failed on a 429 that
// way). The harnesses trust 127.0.0.1 as a proxy (clientip.Use), so a spec
// that makes auth-tier requests (sign-in, signup, passkeys, OIDC,
// re-authentication, recovery, gs login) says it is a client of its own
// with an X-Forwarded-For header: test.use({ extraHTTPHeaders: {
// "X-Forwarded-For": ip } }) for the whole file, or asClient
// (signin-helpers.ts) per test. Each address belongs to one spec; a new
// spec takes an unused one and adds it here.
//
//   198.51.100.1        cli-login.spec.ts (e2e_test.go begins its Approve
//                       and Deny handshakes from it)
//   198.51.100.2        reauth.spec.ts (e2e_test.go begins its handshake
//                       from it)
//   198.51.100.3        signup.spec.ts
//   198.51.100.4        passkeys.spec.ts
//   198.51.100.5        recovery.spec.ts
//   198.51.100.11-12    oidc.spec.ts (.12 is its second browser)
//   198.51.100.20-22    signin-prod-shape.spec.ts
//   198.51.100.31-33    signin-github-link.spec.ts
//   198.51.100.40-46    signin-github.spec.ts
//   198.51.100.50       recovery-codes.spec.ts
//   198.51.100.61-67    signin-github-safety.spec.ts
//   198.51.100.70       no-github.spec.ts
//   198.51.100.80       setup.spec.ts
//   203.0.113.9         no spec: e2e_test.go begins cli-login.spec.ts's
//                       "another network" handshake from it, and the
//                       spec checks the page shows it
//
// The other specs make no auth-tier requests and stay on 127.0.0.1.

// requireServer fails the file, loudly, when the harness's server at base
// (exported as the variable name) is missing or does not answer /login. A
// skip here would hide a broken server, as a 1.5 s probe of a cold server's
// homepage once did; the 10 s allows a cold start.
export async function requireServer(request: APIRequestContext, base: string, name: string) {
  expect(base, `the e2e harness did not export ${name}; run the specs with mage ui e2e`).not.toBe(
    "",
  );
  const res = await request.get(`${base}/login`, { timeout: 10_000 });
  expect(res.ok(), `${base}/login answered ${res.status()}`).toBeTruthy();
}

// requireEnv returns the value the harness exported as name, and fails the
// test when it exported none: a missing fixture is a broken harness, not a
// reason to skip.
export function requireEnv(name: string): string {
  const v = process.env[name] ?? "";
  expect(v, `the e2e harness did not export ${name}; run the specs with mage ui e2e`).not.toBe("");
  return v;
}

// signIn adds the session cookie the harness exported as envName for base,
// failing the test when the harness exported none.
export async function signIn(context: BrowserContext, base: string, envName = "TEST_SESSION") {
  await context.addCookies([{ name: "gs_session", value: requireEnv(envName), url: base }]);
}
