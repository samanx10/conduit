/**
 * What to tell someone when a gateway call fails (audit CUX-08). Before this,
 * every failure read "Gateway not reachable" with a `go run` hint, so a 403
 * looked like an outage and an expired session like a crash.
 *
 * Pure: components/app/governance/ApiProblem renders the result.
 */

export type ProblemKind = "unreachable" | "session" | "forbidden" | "not_found" | "conflict" | "rate_limited" | "server" | "other";

export type Problem = {
  kind: ProblemKind;
  title: string;
  body: string;
  /** Show a Retry button (the failure may be temporary). */
  retry: boolean;
  /** Show "Sign in again". */
  signIn: boolean;
  /** Show the local-dev hint about starting the gateway (development builds only). */
  devHint: boolean;
};

export function describeApiProblem(status: number | null, detail: string, code?: string | null): Problem {
  const base = { retry: false, signIn: false, devHint: false };
  if (status === null) {
    return {
      ...base,
      kind: "unreachable",
      title: "Can't reach the gateway",
      body: /timed out/i.test(detail)
        ? "The gateway took too long to answer. It may be busy or restarting."
        : "The gateway didn't answer. It may be restarting.",
      retry: true,
      devHint: true,
    };
  }
  if (status === 401) {
    return { ...base, kind: "session", title: "Your session expired", body: "Sign in again to keep working in this workspace.", signIn: true };
  }
  if (status === 403) {
    const closed = code === "WORKSPACE_CLOSED";
    return {
      ...base,
      kind: "forbidden",
      title: closed ? "This workspace was deleted" : "You can't open this",
      body: detail && detail !== "Forbidden" ? detail : "Your role in this workspace doesn't allow it. Ask a workspace admin.",
    };
  }
  if (status === 404) {
    return { ...base, kind: "not_found", title: "Not found", body: detail && detail !== "Not Found" ? detail : "It may have been deleted, or it belongs to another workspace." };
  }
  if (status === 409) {
    return { ...base, kind: "conflict", title: "That changed meanwhile", body: detail || "Someone else changed this. Reload to see the latest.", retry: true };
  }
  if (status === 429) {
    return { ...base, kind: "rate_limited", title: "Too many requests", body: "Wait a moment, then try again.", retry: true };
  }
  if (status >= 500) {
    return {
      ...base,
      kind: "server",
      title: "The gateway hit an error",
      body: status === 503 ? "It isn't ready yet (a dependency is down). Trying again in a moment usually works." : "Trying again usually works. If it keeps happening, quote the reference below.",
      retry: true,
      devHint: status === 503,
    };
  }
  return { ...base, kind: "other", title: "That didn't work", body: detail || `The gateway answered ${status}.`, retry: true };
}
