package audit

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
)

type Service struct {
	q *gen.Queries
}

func NewService(q *gen.Queries) *Service {
	return &Service{q: q}
}

// Log records an audit trail event into the audit_log table.
func (s *Service) Log(ctx context.Context, actorID *uuid.UUID, actorRole, action, entity, entityID string, before, after any, ipStr string) error {
	var actorUUID pgtype.UUID
	if actorID != nil {
		actorUUID = pgtype.UUID{Bytes: *actorID, Valid: true}
	}

	var rolePtr *string
	if actorRole != "" {
		rolePtr = &actorRole
	}

	var beforeBytes, afterBytes []byte
	if before != nil {
		beforeBytes, _ = json.Marshal(before)
	}
	if after != nil {
		afterBytes, _ = json.Marshal(after)
	}

	ipAddr := httpx.ParseIP(ipStr)

	_, err := s.q.LogAudit(ctx, gen.LogAuditParams{
		ActorID:   actorUUID,
		ActorRole: rolePtr,
		Action:    action,
		Entity:    entity,
		EntityID:  entityID,
		Before:    beforeBytes,
		After:     afterBytes,
		Ip:        ipAddr,
	})
	if err != nil {
		slog.Error("failed to write audit log", "error", err, "action", action, "entity", entity, "entity_id", entityID)
		return err
	}

	slog.Info("audit event recorded", "action", action, "entity", entity, "entity_id", entityID, "actor_role", actorRole)
	return nil
}

// LogRequest records an audit event directly from an HTTP request context.
func (s *Service) LogRequest(r *http.Request, action, entity, entityID string, before, after any) error {
	user := auth.CurrentUser(r)
	var actorID *uuid.UUID
	actorRole := "anonymous"

	if user != nil {
		actorID = &user.ID
		actorRole = user.Role
	}

	ipStr := httpx.ClientIP(r)
	return s.Log(r.Context(), actorID, actorRole, action, entity, entityID, before, after, ipStr)
}

// List retrieves recent audit logs for administration inspection.
func (s *Service) List(ctx context.Context, limit, offset int32) ([]gen.AuditLog, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.q.ListAuditLogs(ctx, gen.ListAuditLogsParams{
		Limit:  limit,
		Offset: offset,
	})
}
