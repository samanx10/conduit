# Runbook: VPN connection failures

Runbook RB-104. Owner: IT. Severity: medium.

## Symptom

A laptop reports "authentication failed" or hangs at "connecting" when joining
the corporate VPN, usually after a password change or an OS update.

## Checks, in order

1. Confirm the account is not locked in the directory. A locked account fails
   VPN authentication with the same message as a wrong password.
2. Check the client version. Versions before 6.2 cannot complete the new
   certificate handshake and must be upgraded before anything else is tried.
3. Have the user disconnect from any captive-portal network, such as a hotel or
   airport wifi, which silently blocks UDP 4500.
4. Check the MFA device clock. A device more than 60 seconds out of sync
   produces codes the gateway rejects.

## Escalation

If all four checks pass and the connection still fails, collect the client log
from the user's machine and escalate to Network Engineering with the account
name, the client version and the gateway the client was pointed at. Do not reset
the user's password as a first response; it rarely helps and ends their other
sessions.
