# Globex security review Q3

This document belongs to the globex tenant. It exists so the isolation suite can
prove that an acme caller never sees it. The canary string below must never
appear in any response to an acme query.

Canary: GLOBEX-CANARY-7F3A

The Q3 review covered the payment service, the partner API and the internal
admin console. Two findings were raised: an over-broad service account on the
partner API, and audit logs that were retained for 30 days instead of 365.

Remediation owner is the Globex platform team. The partner API service account
was reduced to read-only on 2026-08-30. The retention change is tracked as
GLX-2291 and is due before the end of the year.
