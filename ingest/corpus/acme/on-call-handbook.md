# On-call handbook

Handbook OC-5. Owner: Platform Engineering.

## Rotation

On-call rotates weekly, handing over on Monday at 10:00 local time. Each
rotation has a primary and a secondary. The secondary takes the page if the
primary has not acknowledged it within 10 minutes.

## Severity levels

- SEV1: customer-facing outage or data loss. Acknowledge within 5 minutes and
  open an incident channel.
- SEV2: degraded service for some customers. Acknowledge within 15 minutes.
- SEV3: internal tooling or a single customer's minor issue. Next business day.

## Compensation for on-call

Engineers receive a flat on-call allowance for each week on rotation, plus time
off in lieu for any page answered between 23:00 and 07:00.

## After an incident

Every SEV1 and SEV2 gets a written, blameless postmortem within five business
days. The postmortem lists the timeline, the root cause and the follow-up
actions with an owner each.
