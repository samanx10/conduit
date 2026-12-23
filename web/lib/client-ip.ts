/**
 * Where Better Auth reads the client IP for its per-IP limits (sign-in, sign-up,
 * reset emails, demo sign-ins). Any client can send forwarding headers, so the
 * app must only trust a header that its one proxy sets, replacing the client's
 * value (AUDIT CD-017).
 *
 * - AUTH_IP_HEADERS: comma-separated header names, read in order, such as
 *   `cf-connecting-ip` or `x-real-ip`. A header holding several addresses is
 *   ignored unless AUTH_TRUSTED_PROXIES names the hops that appended them.
 * - AUTH_TRUSTED_PROXIES: comma-separated proxy IPs or CIDRs; the forwarded
 *   chain is walked right to left past them.
 *
 * Vercel replaces X-Forwarded-For with the real client address, so the default
 * is safe there. Anywhere else on a public https origin the headers must be set
 * explicitly: a guessed default would either trust spoofed values or put every
 * visitor in one bucket.
 */

/** Reads AUTH_IP_HEADERS, AUTH_TRUSTED_PROXIES and VERCEL. */
export type ClientIpEnv = Readonly<Record<string, string | undefined>>;

export type ClientIpOptions = { ipAddressHeaders: string[]; trustedProxies?: string[] };

const HEADER_NAME = /^[a-z0-9-]+$/;
const PROXY = /^[0-9a-f:.]+(\/\d{1,3})?$/i;

function list(value: string | undefined): string[] {
  return (value ?? "")
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean);
}

export function clientIpOptions(env: ClientIpEnv, baseURL: string): ClientIpOptions {
  const headers = list(env.AUTH_IP_HEADERS).map((h) => h.toLowerCase());
  for (const header of headers) {
    if (!HEADER_NAME.test(header)) throw new Error(`AUTH_IP_HEADERS: ${JSON.stringify(header)} is not a header name`);
  }
  const proxies = list(env.AUTH_TRUSTED_PROXIES);
  for (const proxy of proxies) {
    if (!PROXY.test(proxy)) throw new Error(`AUTH_TRUSTED_PROXIES: ${JSON.stringify(proxy)} is not an IP or CIDR`);
  }

  const publicOrigin = baseURL.startsWith("https://") && !/^https:\/\/(localhost|127\.0\.0\.1)(:|\/|$)/.test(baseURL);
  if (headers.length === 0 && publicOrigin && env.VERCEL !== "1") {
    throw new Error(
      "AUTH_IP_HEADERS is not set. Name the header your one reverse proxy sets to the client IP " +
        "(for example cf-connecting-ip or x-real-ip) before serving " +
        baseURL,
    );
  }

  return {
    ipAddressHeaders: headers.length > 0 ? headers : ["x-forwarded-for"],
    ...(proxies.length > 0 ? { trustedProxies: proxies } : {}),
  };
}
