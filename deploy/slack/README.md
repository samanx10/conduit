# Slack approvals

Each Conduit deployment uses one Slack app. Copy [manifest.yaml](manifest.yaml), replace the example web and gateway hosts, and create a Slack app from the manifest. The gateway must already answer Slack's signed URL verification request at `POST /v1/slack/actions` when you enable events.

Set `SLACK_CLIENT_ID`, `SLACK_CLIENT_SECRET` and `SLACK_SIGNING_SECRET` on the gateway, along with its existing `CONDUIT_SECRETS_KEY`. Set `WEB_PUBLIC_URL` to the same HTTPS origin as the manifest callback. Restart the gateway after applying migration 00250. Slack uses `chat:write` for messages and edits, `chat:write.public` for public channels the bot has not joined, and `incoming-webhook` for the install-time channel picker. Invite the app to any private channel you select.

1. In **Settings → Notifications**, select **Add Slack approval channel** and choose the channel in Slack.
2. Send a test from Settings. If Slack reports a missing private channel, invite the app and retry.
3. When a held call appears, click **Approve** or **Reject**. The first click starts account linking. Check both identities in Conduit, confirm, then return to Slack and click the decision again.

The approver needs to be a current workspace owner or admin. Workspace self-approval rules also apply in Slack. If the message cannot show the complete, unredacted arguments, use **Review in Conduit** to approve. Slack can still reject.

To restore an uninstalled or revoked app, choose **Reconnect Slack** in the affected row and select the same channel. Legacy Slack webhook channels can continue to deliver one-way notifications.

References [Slack request signing](https://docs.slack.dev/authentication/verifying-requests-from-slack/) and [chat.postMessage scopes](https://docs.slack.dev/reference/methods/chat.postMessage/).
