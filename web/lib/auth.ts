import { randomBytes } from "node:crypto";

// No `import "server-only"` here: the Better Auth CLI loads this file outside Next
// to run migrations. Pages and actions reach it only through lib/session.ts, which is guarded.
import { betterAuth } from "better-auth";
import { APIError } from "better-auth/api";
import { nextCookies } from "better-auth/next-js";
import { anonymous, jwt, lastLoginMethod, organization } from "better-auth/plugins";

import {
  PASSWORD_MAX_LENGTH,
  PASSWORD_MIN_LENGTH,
  RESET_PASSWORD_EXPIRES_IN,
  VERIFY_EMAIL_EXPIRES_IN,
} from "@/lib/auth-policy";
import { trackAuthEmail } from "@/lib/auth-email";
import { clientIpOptions } from "@/lib/client-ip";
import { db } from "@/lib/db";
import { actionEmail, sendEmail } from "@/lib/email";
import { newWorkspaceId, parseAssignableRole } from "@/lib/members";
import { product } from "@/lib/product";
import { workspaceAccess } from "@/lib/workspace-db";
import { apiClaims } from "@/lib/workspace-role";

// On Vercel, preview deployments get their own URL and usually no BETTER_AUTH_URL;
// VERCEL_URL is set by the platform for every build and runtime, so fall back to it.
// OAuth callbacks still need the real domain, so production must set BETTER_AUTH_URL.
const baseURL =
  process.env.BETTER_AUTH_URL ??
  (process.env.VERCEL_URL ? `https://${process.env.VERCEL_URL}` : requiredEnv("BETTER_AUTH_URL"));

/**
 * Social providers are enabled only when their credentials exist, so local dev
 * works with email + password and "Continue as demo" before any OAuth app is registered.
 */
const socialProviders = {
  ...(process.env.GOOGLE_CLIENT_ID && process.env.GOOGLE_CLIENT_SECRET
    ? {
        google: {
          clientId: process.env.GOOGLE_CLIENT_ID,
          clientSecret: process.env.GOOGLE_CLIENT_SECRET,
          // openid, email, profile only: non-sensitive, so no Google verification review.
          scope: ["openid", "email", "profile"],
          disableDefaultScope: true,
          prompt: "select_account" as const,
        },
      }
    : {}),
  ...(process.env.GITHUB_CLIENT_ID && process.env.GITHUB_CLIENT_SECRET
    ? {
        github: {
          clientId: process.env.GITHUB_CLIENT_ID,
          clientSecret: process.env.GITHUB_CLIENT_SECRET,
          scope: ["read:user", "user:email"],
          disableDefaultScope: true,
        },
      }
    : {}),
};

export type SocialProvider = keyof typeof socialProviders;
export const enabledProviders = Object.keys(socialProviders) as SocialProvider[];

/**
 * The organization plugin's HTTP endpoints, all refused from the browser
 * (disabledPaths only applies to HTTP; auth.api calls from server actions are
 * unaffected). Exposed, they would let an admin rename or a member leave
 * without the admin log, or create workspaces outside onboarding.
 */
const ORGANIZATION_PATHS = [
  "create", "check-slug", "update", "delete", "get-organization", "get-full-organization", "set-active", "list",
  "invite-member", "accept-invitation", "reject-invitation", "cancel-invitation", "get-invitation",
  "list-invitations", "list-user-invitations", "remove-member", "update-member-role", "get-active-member",
  "leave", "list-members", "get-active-member-role", "create-team", "remove-team", "update-team",
  "list-teams", "set-active-team", "list-user-teams", "list-team-members", "add-team-member",
  "remove-team-member", "has-permission", "create-role", "delete-role", "list-roles", "get-role", "update-role",
].map((p) => `/organization/${p}`);

/** Invitations stay open for a week: people are invited while away. */
const INVITATION_EXPIRES_IN = 60 * 60 * 24 * 7;

// Placeholders from compose, CI and the image build. Fine on localhost; on a
// real host they would sign sessions and seal the JWKS key with a public value.
const PLACEHOLDER_SECRETS = /not-a-secret|not-used-for-anything-real/;

function authSecret(): string {
  const secret = requiredEnv("BETTER_AUTH_SECRET");
  if (PLACEHOLDER_SECRETS.test(secret) && isPublicOrigin(baseURL)) {
    throw new Error("BETTER_AUTH_SECRET is a placeholder. Set a real secret (openssl rand -base64 32) before serving " + baseURL);
  }
  return secret;
}

export const auth = betterAuth({
  appName: product.name,
  baseURL,
  secret: authSecret(),
  // GET /token would hand the gateway's bearer token to any script on the page.
  // Server code mints it through auth.api.getToken (lib/api.ts), which this
  // does not affect.
  disabledPaths: ["/token", ...ORGANIZATION_PATHS],
  database: db,
  socialProviders,

  emailAndPassword: {
    enabled: true,
    // No session until the email is confirmed. This also turns on Better Auth's
    // enumeration protection: signing up with a taken email returns the same
    // response as a new one, and the real owner gets a notice instead.
    requireEmailVerification: true,
    minPasswordLength: PASSWORD_MIN_LENGTH,
    maxPasswordLength: PASSWORD_MAX_LENGTH,
    resetPasswordTokenExpiresIn: RESET_PASSWORD_EXPIRES_IN,
    // A reset means the old password may be known to someone else: end every session.
    revokeSessionsOnPasswordReset: true,
    sendResetPassword: async ({ user, url }) => {
      await sendEmail(
        actionEmail(user.email, {
          appName: product.name,
          subject: `Reset your ${product.name} password`,
          intro: `Someone asked to reset the password for your ${product.name} account. The link works once and expires in 30 minutes.`,
          action: "Choose a new password",
          url,
          outro: "If you didn't ask for this, ignore this email. Your password stays the same.",
        }),
      );
    },
    onPasswordReset: async ({ user }) => {
      await sendEmail(
        actionEmail(user.email, {
          appName: product.name,
          subject: `Your ${product.name} password was changed`,
          intro: `The password for your ${product.name} account was just changed, and every signed-in device was signed out.`,
          action: "Sign in",
          url: `${baseURL}/login`,
          outro: `If this wasn't you, reset your password now from the sign-in page and reply to this email.`,
        }),
      );
    },
    onExistingUserSignUp: async ({ user }) => {
      await trackAuthEmail(
        sendEmail(
          actionEmail(user.email, {
            appName: product.name,
            subject: `Sign-up attempt for your ${product.name} account`,
            intro: `Someone tried to create a ${product.name} account with this email, which already has one. Nothing changed.`,
            action: "Sign in",
            url: `${baseURL}/login`,
            outro: "If it was you, sign in instead. If you've forgotten your password, reset it from the sign-in page.",
          }),
        ),
      );
    },
  },

  emailVerification: {
    sendOnSignUp: true,
    // An unverified user who signs in (with the right password) gets a fresh link.
    sendOnSignIn: true,
    autoSignInAfterVerification: true,
    expiresIn: VERIFY_EMAIL_EXPIRES_IN,
    sendVerificationEmail: async ({ user, url }) => {
      await trackAuthEmail(
        sendEmail(
          actionEmail(user.email, {
            appName: product.name,
            subject: `Confirm your email for ${product.name}`,
            intro: `Confirm this address to finish creating your ${product.name} account. The link expires in 24 hours.`,
            action: "Confirm email",
            url,
            outro: "If you didn't create an account, ignore this email and nothing will happen.",
          }),
        ),
      );
    },
  },

  user: {
    additionalFields: {
      // Server-owned (`input: false`): a client can never set its own role or
      // workspace, because both end up as trusted JWT claims for the API.
      role: { type: "string", required: false, defaultValue: "user", input: false },
      workspaceId: { type: "string", required: false, input: false },
      workspaceName: { type: "string", required: false, input: false },
    },
  },

  account: {
    // ADR-001: link accounts on a verified email from a trusted provider. Better Auth
    // also requires the local user's email to be verified first (requireLocalEmailVerified,
    // on by default), so an unconfirmed password sign-up can't capture a Google/GitHub login.
    accountLinking: { enabled: true, trustedProviders: ["google", "github"] },
  },

  session: {
    expiresIn: 60 * 60 * 24 * 7,
    updateAge: 60 * 60 * 24,
    // No cookie cache: it would keep a revoked session valid for its maxAge.
    // One indexed session lookup per request is cheap at this scale.
  },

  databaseHooks: {
    user: {
      create: {
        // Demo users get the demo role and the shared seeded workspace.
        before: async (user) => {
          if ((user as { isAnonymous?: boolean }).isAnonymous) {
            return {
              data: {
                ...user,
                name: "Demo user",
                role: "demo",
                workspaceId: product.demoWorkspace,
                workspaceName: "Demo",
              },
            };
          }
          return { data: user };
        },
      },
    },
  },

  rateLimit: {
    // On in production by default; DB storage so limits hold across app instances.
    storage: "database",
    window: 60,
    max: 100,
    customRules: {
      // The public demo spends real money: throttle demo sign-ins per IP.
      "/sign-in/anonymous": { window: 60 * 10, max: 3 },
      "/sign-in/social": { window: 60, max: 10 },
      // Password guessing and email-sending endpoints get tight per-IP limits.
      "/sign-in/email": { window: 60, max: 5 },
      "/sign-up/email": { window: 60 * 10, max: 5 },
      "/request-password-reset": { window: 60 * 10, max: 3 },
      "/send-verification-email": { window: 60 * 10, max: 3 },
      "/reset-password": { window: 60 * 10, max: 10 },
    },
  },

  onAPIError: { errorURL: "/auth/error" },

  advanced: {
    cookiePrefix: product.name.toLowerCase(),
    // Secure cookies whenever we're served over https (prod), even if NODE_ENV says otherwise.
    useSecureCookies: baseURL.startsWith("https://"),
    // Per-IP limits trust only the header the deploy names (lib/client-ip.ts).
    ipAddress: clientIpOptions(process.env, baseURL),
  },

  plugins: [
    anonymous({ emailDomainName: "demo.invalid" }),
    lastLoginMethod(),
    // A workspace is an organization (Phase 8 W1 item 2, assumption A1):
    // members with owner/admin/member, email invitations, and teams as the
    // groups document ACLs name. Every endpoint is closed to the browser
    // (ORGANIZATION_PATHS): server actions call auth.api, check the rules in
    // lib/members.ts and record each change in the admin log.
    organization({
      creatorRole: "owner",
      membershipLimit: 100,
      // Workspaces one person may belong to (the switcher stays usable).
      organizationLimit: 20,
      invitationExpiresIn: INVITATION_EXPIRES_IN,
      cancelPendingInvitationsOnReInvite: true,
      // Accepting proves the address: the invited person must have confirmed it.
      requireEmailVerificationOnInvitation: true,
      teams: { enabled: true, defaultTeam: { enabled: false }, allowRemovingAllTeams: true },
      schema: {
        // The slug is what the token's `groups` claim and a document's ACL
        // carry. Set once, at creation: renaming a group must not change
        // who can see a document.
        team: { additionalFields: { slug: { type: "string", required: true, input: true } } },
      },
      sendInvitationEmail: async ({ id, email, organization: org, inviter, role }) => {
        await sendEmail(
          actionEmail(email, {
            appName: product.name,
            subject: `${inviter.user.name || inviter.user.email} invited you to ${org.name} on ${product.name}`,
            intro: `${inviter.user.name || inviter.user.email} invited you to join the ${org.name} workspace on ${product.name} as ${role === "admin" ? "an admin" : "a member"}. The link expires in 7 days.`,
            action: "Accept the invitation",
            url: `${baseURL}/invite/${encodeURIComponent(id)}`,
            outro: "If you weren't expecting this, ignore this email. Nothing happens until you accept.",
          }),
        );
      },
      organizationHooks: {
        // Workspace ids keep the format onboarding always used (wor_ + 16
        // hex), so they read the same as the gateway's tenant ids.
        beforeCreateOrganization: async ({ organization: org }) => {
          const id = newWorkspaceId((n) => randomBytes(n).toString("hex"));
          return { data: { ...org, id, slug: id } };
        },
        // Owner is never invited; it moves only by transfer.
        beforeCreateInvitation: async ({ invitation }) => {
          if (!parseAssignableRole(invitation.role).ok) {
            throw new APIError("BAD_REQUEST", { message: "Invite as a member or an admin." });
          }
        },
      },
    }),
    jwt({
      jwt: {
        issuer: baseURL,
        audience: product.apiAudience,
        expirationTime: "15m",
        // Only what the API needs (contract K1): role, groups, name, email,
        // the admin count and the tenant, all from the active workspace
        // membership. `sub` (user id) is added by the plugin.
        definePayload: async ({ user, session }) =>
          apiClaims(user, product.workspaceClaim, await workspaceAccess(user, session.activeOrganizationId)),
      },
      // Tokens are minted server-side on demand (lib/api.ts); don't sign one on every get-session.
      disableSettingJwtHeader: true,
    }),
    nextCookies(), // must stay last
  ],
});

export type Session = typeof auth.$Infer.Session;

/** True for an https origin that is not this machine. */
export function isPublicOrigin(url: string): boolean {
  try {
    const { protocol, hostname } = new URL(url);
    return protocol === "https:" && !["localhost", "127.0.0.1", "::1"].includes(hostname);
  } catch {
    return false;
  }
}

function requiredEnv(name: string): string {
  const value = process.env[name];
  if (!value) {
    throw new Error(`Missing required environment variable ${name}. See .env.example.`);
  }
  return value;
}
