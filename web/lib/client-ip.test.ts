import assert from "node:assert/strict";
import { test } from "node:test";

import { clientIpOptions } from "./client-ip.ts";

test("local development keeps the x-forwarded-for default", () => {
  assert.deepEqual(clientIpOptions({}, "http://localhost:3000"), { ipAddressHeaders: ["x-forwarded-for"] });
  assert.deepEqual(clientIpOptions({}, "https://localhost:3000"), { ipAddressHeaders: ["x-forwarded-for"] });
});

test("Vercel keeps the default: it replaces X-Forwarded-For with the client address", () => {
  assert.deepEqual(clientIpOptions({ VERCEL: "1" }, "https://conduit.example.com"), {
    ipAddressHeaders: ["x-forwarded-for"],
  });
});

test("a public https origin elsewhere must name its proxy header", () => {
  assert.throws(() => clientIpOptions({}, "https://conduit.example.com"), /AUTH_IP_HEADERS is not set/);
});

test("headers and trusted proxies are read from the environment", () => {
  assert.deepEqual(
    clientIpOptions(
      { AUTH_IP_HEADERS: " CF-Connecting-IP , x-real-ip", AUTH_TRUSTED_PROXIES: "10.0.0.5, 10.1.0.0/24" },
      "https://conduit.example.com",
    ),
    { ipAddressHeaders: ["cf-connecting-ip", "x-real-ip"], trustedProxies: ["10.0.0.5", "10.1.0.0/24"] },
  );
});

test("malformed values are refused at startup", () => {
  assert.throws(() => clientIpOptions({ AUTH_IP_HEADERS: "x forwarded" }, "http://localhost:3000"), /not a header name/);
  assert.throws(() => clientIpOptions({ AUTH_TRUSTED_PROXIES: "proxy.internal" }, "http://localhost:3000"), /not an IP/);
});
