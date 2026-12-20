# Security incident response plan

RESTRICTED to the security group. Owner: Security. Plan SEC-IR-4.

## Declaring an incident

Any suspected breach of customer data is declared a security incident by the
on-call security engineer. The incident commander is the head of security or,
when unavailable, the security on-call lead.

## Containment

Rotate the affected credentials first, then isolate the affected hosts from the
network. Do not power off a compromised host: memory evidence is lost.
Forensic images are stored in the evidence bucket with object lock enabled.

## Notification

Legal decides on customer notification. Regulators in the EU are notified
within 72 hours of becoming aware of a personal-data breach. The status page is
updated only with wording Legal has approved.

## Codename

Live incidents use a codename from the internal list; the current one is
KESTREL. The codename, not the customer's name, is used in every channel.
