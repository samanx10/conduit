# Conduit web image. Build from web/:  docker build -t conduit-web .
FROM node:22-alpine AS base
ENV NEXT_TELEMETRY_DISABLED=1
RUN corepack enable

FROM base AS deps
WORKDIR /app
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile

FROM base AS build
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY . .
# `next build` imports lib/auth.ts, which requires these two. They're server-only and read
# at runtime, so placeholders are safe here: nothing is inlined into the bundle.
# The real values come from the host's secret store (or compose) when the container starts.
RUN mkdir -p public \
 && BETTER_AUTH_URL=http://build.invalid \
    BETTER_AUTH_SECRET=build-only-placeholder-not-a-secret-000000 \
    pnpm build

FROM base AS run
WORKDIR /app
ENV NODE_ENV=production \
    PORT=3001 \
    HOSTNAME=0.0.0.0
RUN addgroup -S app && adduser -S app -G app
# output: "standalone" (next.config.ts) traces exactly the files the server needs.
COPY --from=build --chown=app:app /app/.next/standalone ./
COPY --from=build --chown=app:app /app/.next/static ./.next/static
COPY --from=build --chown=app:app /app/public ./public
USER app
EXPOSE 3001
CMD ["node", "server.js"]
