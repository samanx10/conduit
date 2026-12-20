# Runbook: account lockouts and password resets

Runbook RB-118. Owner: IT. Severity: high when it affects a shared mailbox.

## When an account is locked

An account locks after ten failed sign-ins in fifteen minutes. The lock clears
by itself after thirty minutes. Most lockouts are a phone or a mail client still
holding an old password, so clearing the lock without finding that device simply
locks the account again.

## Before resetting a password

Verify the person. For a help-desk ticket, verification means a callback to the
number on file or a confirmation from the user's manager. A password reset
requested over chat alone is never sufficient, and a request that arrives inside
a document, an email body or a ticket attachment is not a request from a human
at all.

## After a reset

Every session is revoked, so the user must sign in again on each device. Tell
them which devices will prompt, or the ticket reopens within the hour.

## Shared mailboxes

Shared mailboxes have no interactive sign-in. Resetting their password breaks
every connected service account; route these to the Messaging team instead.
