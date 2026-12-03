package main

import (
	"context"
	"encoding/json"
	"net/http"

	"go.idp.xyz/idp-gateway/internal/egressauthz/adapters/revokerclient"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// revokers 把 revokerclient（egressauthz 上下文）接成控制台的 ports.Revoker：一个出站池一个客户端。
// 应答的整理沿用原来控制台的 finish：outcome、http_status，加上状态或撤销表。
type revokers struct {
	byPool map[string]*revokerclient.Client
}

var _ ports.Revoker = (*revokers)(nil)

func (r *revokers) client(pool string) (*revokerclient.Client, ports.Reply, bool) {
	if c := r.byPool[pool]; c != nil {
		return c, ports.Reply{}, true
	}
	return nil, jsonReply(http.StatusNotFound, map[string]string{"error": "revoker_not_configured"}), false
}

func (r *revokers) List(ctx context.Context, pool string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	return report(c.List(ctx), "list", ""), nil
}

func (r *revokers) ListBans(ctx context.Context, pool string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	return report(c.ListBans(ctx), "list", ""), nil
}

func (r *revokers) Revoke(ctx context.Context, pool, account, reason string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	result, err := c.Revoke(ctx, account, reason)
	if err != nil {
		return jsonReply(http.StatusBadRequest, map[string]string{"error": "bad_request"}), nil
	}
	return report(result, "account", account), nil
}

func (r *revokers) Restore(ctx context.Context, pool, account string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	result, err := c.Restore(ctx, account)
	if err != nil {
		return jsonReply(http.StatusBadRequest, map[string]string{"error": "bad_request"}), nil
	}
	return report(result, "account", account), nil
}

func (r *revokers) Ban(ctx context.Context, pool, operation, reason string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	result, err := c.Ban(ctx, operation, reason)
	if err != nil {
		return jsonReply(http.StatusBadRequest, map[string]string{"error": "bad_request"}), nil
	}
	return report(result, "operation", operation), nil
}

func (r *revokers) Unban(ctx context.Context, pool, operation string) (ports.Reply, error) {
	c, miss, ok := r.client(pool)
	if !ok {
		return miss, nil
	}
	result, err := c.Unban(ctx, operation)
	if err != nil {
		return jsonReply(http.StatusBadRequest, map[string]string{"error": "bad_request"}), nil
	}
	return report(result, "operation", operation), nil
}

func report(result revokerclient.Result, kind, subject string) ports.Reply {
	body := map[string]any{"outcome": string(result.Outcome), "http_status": result.Status}
	if result.State != nil {
		body["changed"] = result.State.Changed
		body["revocation_epoch"] = result.State.Epoch
		switch kind {
		case "operation":
			body["banned"] = result.State.Banned
			body["operation_id"] = subject
		case "account":
			body["revoked"] = result.State.Revoked
			body["account_id"] = subject
		}
	}
	if result.Table != nil {
		rows := make([]map[string]string, 0, len(result.Table.Rows))
		for _, row := range result.Table.Rows {
			rows = append(rows, map[string]string{"account_id": row.AccountID, "revoked_at": row.RevokedAt, "revoked_by": row.RevokedBy, "reason": row.Reason})
		}
		body["revocation_epoch"] = result.Table.Epoch
		body["revoked_accounts"] = rows
	}
	if result.Bans != nil {
		rows := make([]map[string]string, 0, len(result.Bans.Rows))
		for _, row := range result.Bans.Rows {
			rows = append(rows, map[string]string{"operation_id": row.OperationID, "banned_at": row.BannedAt, "banned_by": row.BannedBy, "reason": row.Reason})
		}
		body["revocation_epoch"] = result.Bans.Epoch
		body["banned_operations"] = rows
	}
	return jsonReply(statusOf(result), body)
}

func statusOf(result revokerclient.Result) int {
	switch result.Outcome {
	case revokerclient.OutcomeRevoked, revokerclient.OutcomeLifted, revokerclient.OutcomeListed, revokerclient.OutcomeBanned:
		return http.StatusOK
	}
	if result.Status != 0 {
		return result.Status
	}
	return http.StatusBadGateway
}

func jsonReply(status int, body any) ports.Reply {
	raw, _ := json.Marshal(body)
	return ports.Reply{Status: status, Body: raw}
}
