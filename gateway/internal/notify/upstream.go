package notify

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/jackc/pgx/v5"
)

const EventUpstreamAuthFailed = "upstream.auth_failed"

// UpstreamAuthFailed is called in the transaction that first marks a grant
// failed. Existing notification destinations receive one reconnect notice.
func (s *Service) UpstreamAuthFailed(ctx context.Context, tx pgx.Tx, tenant, id, name string) error {
	body, err := json.Marshal(Payload{Type: EventUpstreamAuthFailed, Workspace: tenant,
		Message: name + " needs a new sign-in. A workspace admin can reconnect it in Conduit.",
		Links:   Links{Server: s.cfg.WebURL + "/app/tools/" + url.PathEscape(id)},
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO notification_outbox (tenant_id,channel_id,event,payload)
		SELECT tenant_id,id,$2,$3 FROM notification_channels WHERE tenant_id=$1 AND enabled`,
		tenant, EventUpstreamAuthFailed, body)
	return err
}
