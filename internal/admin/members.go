package admin

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

type adminMemberRowView struct {
	ID                string
	FullName          string
	Email             string
	Phone             string
	Role              string
	IsActive          bool
	IsAnonymised      bool
	IsVerified        bool
	JoinedAtStr       string
	LastLoginStr      string
	ConfirmedBookings int32
}

func (h *Handler) ListMembers(w http.ResponseWriter, r *http.Request) {
	user := auth.CurrentUser(r)
	if user == nil || user.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	show := strings.TrimSpace(r.URL.Query().Get("show"))
	switch show {
	case "new7", "unverified", "staff", "admin", "inactive":
	default:
		show = "all"
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	escapedQ := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)

	page := 1
	if pStr := strings.TrimSpace(r.URL.Query().Get("page")); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
			page = p
		}
	}
	offset := int32((page - 1) * 50)

	summary, err := h.db.Queries.GetAdminMemberSummary(r.Context())
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load member summary", err)
		return
	}

	totalRows, err := h.db.Queries.CountAdminMembers(r.Context(), gen.CountAdminMembersParams{
		ShowFilter:   show,
		EscapedQuery: escapedQ,
	})
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to count members", err)
		return
	}

	rows, err := h.db.Queries.ListAdminMembers(r.Context(), gen.ListAdminMembersParams{
		ShowFilter:   show,
		EscapedQuery: escapedQ,
		PageOffset:   offset,
	})
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to load members", err)
		return
	}

	loc, locErr := time.LoadLocation("Africa/Nairobi")
	if locErr != nil {
		loc = time.FixedZone("EAT", 3*3600)
	}

	views := make([]adminMemberRowView, 0, len(rows))
	for _, row := range rows {
		if row.AnonymisedAt.Valid {
			views = append(views, adminMemberRowView{
				ID:           row.ID.String(),
				FullName:     "Anonymised",
				Role:         row.Role,
				IsActive:     row.IsActive,
				IsAnonymised: true,
				JoinedAtStr:  row.CreatedAt.In(loc).Format("02 Jan 2006"),
				LastLoginStr: "—",
			})
			continue
		}
		phoneStr := ""
		if row.Phone != nil {
			phoneStr = *row.Phone
		}
		lastLoginStr := "Never"
		if row.LastLoginAt.Valid {
			lastLoginStr = row.LastLoginAt.Time.In(loc).Format("02 Jan 2006 3:04 PM")
		}
		views = append(views, adminMemberRowView{
			ID:                row.ID.String(),
			FullName:          row.FullName,
			Email:             row.Email,
			Phone:             phoneStr,
			Role:              row.Role,
			IsActive:          row.IsActive,
			IsVerified:        row.EmailVerifiedAt.Valid,
			JoinedAtStr:       row.CreatedAt.In(loc).Format("02 Jan 2006"),
			LastLoginStr:      lastLoginStr,
			ConfirmedBookings: row.ConfirmedBookings,
		})
	}

	totalPages := (int(totalRows) + 49) / 50
	if totalPages < 1 {
		totalPages = 1
	}

	h.renderAdmin(w, r, "admin/members", web.PageData{
		Title:     "Members | Admin",
		ActiveNav: "admin_members",
		Success:   strings.TrimSpace(r.URL.Query().Get("success")),
		Error:     strings.TrimSpace(r.URL.Query().Get("error")),
		Data: map[string]any{
			"Summary":    summary,
			"Rows":       views,
			"Show":       show,
			"Query":      q,
			"Page":       page,
			"TotalPages": totalPages,
			"TotalRows":  totalRows,
			"HasPrev":    page > 1,
			"HasNext":    page < totalPages,
			"PrevPage":   page - 1,
			"NextPage":   page + 1,
		},
	})
}

func (h *Handler) SendMemberVerification(w http.ResponseWriter, r *http.Request) {
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/admin/members/")
	idStr = strings.TrimSuffix(idStr, "/send-verification")
	targetID, err := uuid.Parse(idStr)
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid member ID", err)
		return
	}

	target, err := h.db.Queries.GetUserByID(r.Context(), targetID)
	if err != nil {
		h.respondError(w, r, http.StatusNotFound, "Member not found", err)
		return
	}
	if target.AnonymisedAt.Valid || !target.IsActive {
		h.respondError(w, r, http.StatusBadRequest, "Cannot send verification email to inactive or anonymised account", nil)
		return
	}
	if target.EmailVerifiedAt.Valid {
		h.respondError(w, r, http.StatusBadRequest, "Member email is already verified", nil)
		return
	}

	windowStart := time.Now().Add(-1 * time.Hour)
	userCnt, uErr := h.db.Queries.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "verify_email_resend:user",
		Key:       target.ID.String(),
		CreatedAt: windowStart,
	})
	ipCnt, iErr := h.db.Queries.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "verify_email_resend:ip",
		Key:       httpx.ClientIP(r),
		CreatedAt: windowStart,
	})
	if (uErr == nil && userCnt >= 3) || (iErr == nil && ipCnt >= 10) {
		h.respondError(w, r, http.StatusTooManyRequests, "Please wait before asking again", nil)
		return
	}

	_ = h.db.Queries.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "verify_email_resend:user",
		Key:    target.ID.String(),
	})
	_ = h.db.Queries.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "verify_email_resend:ip",
		Key:    httpx.ClientIP(r),
	})

	vToken, err := httpx.GenerateRandomToken(32)
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to generate verification token", err)
		return
	}
	vHash := sha256.Sum256([]byte(vToken))

	if txErr := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		if err := q.InvalidateUserAuthTokens(r.Context(), gen.InvalidateUserAuthTokensParams{
			UserID:  target.ID,
			Purpose: "email_verify",
		}); err != nil {
			return fmt.Errorf("invalidate older verify tokens: %w", err)
		}
		if _, err := q.CreateAuthToken(r.Context(), gen.CreateAuthTokenParams{
			UserID:    target.ID,
			Purpose:   "email_verify",
			TokenHash: vHash[:],
			ExpiresAt: time.Now().Add(48 * time.Hour),
		}); err != nil {
			return fmt.Errorf("create verify token: %w", err)
		}
		return nil
	}); txErr != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to create verification token", txErr)
		return
	}

	if h.notify != nil {
		baseURL := h.appBaseURL
		if baseURL == "" {
			baseURL = "https://kisumusocialadventures.co.ke"
		}
		verifyURL := fmt.Sprintf("%s/verify-email?token=%s", baseURL, vToken)
		dedupeKey := fmt.Sprintf("email:verify_email:admin:%s:%x", target.ID.String(), vHash[:8])
		if qErr := h.notify.SendVerifyEmail(r.Context(), target.ID, target.Email, target.FullName, verifyURL, dedupeKey); qErr != nil {
			h.logger.ErrorContext(r.Context(), "failed to queue admin verification email", "error", qErr, "user_id", target.ID.String())
		}
	}

	if h.audit != nil {
		_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "admin_send_verification", "user", target.ID.String(), nil, map[string]any{"target_id": target.ID.String()}, httpx.ClientIP(r))
	}

	http.Redirect(w, r, "/admin/members?success=Verification+email+sent", http.StatusSeeOther)
}

const (
	maxActiveAdmins         = 5
	maxRoleChangesPerHour   = 10
	maxRoleAuthFailures15m  = 5
)

var (
	errAdminCapReached = errors.New("maximum number of admins reached")
	errLastAdmin       = errors.New("cannot remove the last active admin")
)

func (h *Handler) ChangeMemberRole(w http.ResponseWriter, r *http.Request) {
	adminUser := auth.CurrentUser(r)
	if adminUser == nil || adminUser.Role != "admin" {
		h.respondError(w, r, http.StatusForbidden, "Admin access required", nil)
		return
	}

	targetID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid member ID", err)
		return
	}

	if err := r.ParseForm(); err != nil {
		h.respondError(w, r, http.StatusBadRequest, "Invalid form submission", err)
		return
	}

	newRole := strings.TrimSpace(r.FormValue("new_role"))
	switch newRole {
	case "admin", "member", "staff":
	default:
		h.respondError(w, r, http.StatusBadRequest, "Invalid target role", nil)
		return
	}

	if targetID == adminUser.ID {
		h.respondError(w, r, http.StatusBadRequest, "You cannot change your own role.", nil)
		return
	}

	now := time.Now()
	authFailCnt, afErr := h.db.Queries.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "role_change:auth_fail",
		Key:       adminUser.ID.String(),
		CreatedAt: now.Add(-15 * time.Minute),
	})
	if afErr == nil && authFailCnt >= maxRoleAuthFailures15m {
		h.respondError(w, r, http.StatusTooManyRequests, "Too many incorrect password attempts. Please wait before trying again.", nil)
		return
	}

	roleCnt, rcErr := h.db.Queries.CountRateLimit(r.Context(), gen.CountRateLimitParams{
		Bucket:    "role_change:admin",
		Key:       adminUser.ID.String(),
		CreatedAt: now.Add(-1 * time.Hour),
	})
	if rcErr == nil && roleCnt >= maxRoleChangesPerHour {
		h.respondError(w, r, http.StatusTooManyRequests, "Too many role changes. Please wait before trying again.", nil)
		return
	}

	target, err := h.db.Queries.GetUserByID(r.Context(), targetID)
	if err != nil {
		h.respondError(w, r, http.StatusNotFound, "Member not found", err)
		return
	}
	if !target.IsActive || target.AnonymisedAt.Valid {
		h.respondError(w, r, http.StatusBadRequest, "Only active, non-anonymised accounts can have their role changed.", nil)
		return
	}

	confirmEmail := strings.TrimSpace(r.FormValue("confirm_email"))
	if !strings.EqualFold(confirmEmail, target.Email) {
		h.respondError(w, r, http.StatusBadRequest, "Typed email does not match the member's email.", nil)
		return
	}

	adminPassword := r.FormValue("admin_password")
	acting, err := h.db.Queries.GetUserByID(r.Context(), adminUser.ID)
	if err != nil {
		h.respondError(w, r, http.StatusInternalServerError, "Failed to verify admin account", err)
		return
	}
	pwOK, pwErr := auth.CheckPassword(adminPassword, acting.PasswordHash)
	if pwErr != nil || !pwOK {
		_ = h.db.Queries.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
			Bucket: "role_change:auth_fail",
			Key:    adminUser.ID.String(),
		})
		if h.audit != nil {
			_ = h.audit.Log(r.Context(), &adminUser.ID, adminUser.Role, "role_change_wrong_password", "user", target.ID.String(), nil, map[string]any{"attempted_role": newRole}, httpx.ClientIP(r))
		}
		h.respondError(w, r, http.StatusForbidden, "Incorrect password.", nil)
		return
	}

	if newRole == "admin" && !target.EmailVerifiedAt.Valid {
		h.respondError(w, r, http.StatusBadRequest, "Target member must have a verified email before becoming an admin.", nil)
		return
	}

	_ = h.db.Queries.RecordRateLimit(r.Context(), gen.RecordRateLimitParams{
		Bucket: "role_change:admin",
		Key:    adminUser.ID.String(),
	})

	if txErr := h.db.WithTx(r.Context(), func(q *gen.Queries, tx pgx.Tx) error {
		if newRole == "admin" && target.Role != "admin" {
			cnt, err := q.CountActiveAdmins(r.Context())
			if err != nil {
				return fmt.Errorf("count active admins: %w", err)
			}
			if cnt >= maxActiveAdmins {
				return errAdminCapReached
			}
		}
		if target.Role == "admin" && newRole != "admin" {
			cnt, err := q.CountActiveAdmins(r.Context())
			if err != nil {
				return fmt.Errorf("count active admins: %w", err)
			}
			if cnt <= 1 {
				return errLastAdmin
			}
		}

		if _, err := q.UpdateUserRole(r.Context(), gen.UpdateUserRoleParams{
			ID:   target.ID,
			Role: newRole,
		}); err != nil {
			return fmt.Errorf("update user role: %w", err)
		}

		if err := q.RevokeAllUserSessions(r.Context(), target.ID); err != nil {
			return fmt.Errorf("revoke user sessions: %w", err)
		}

		if newRole == "member" {
			if err := q.DeleteAllEventStaffForUser(r.Context(), target.ID); err != nil {
				return fmt.Errorf("delete event staff assignments: %w", err)
			}
		}

		if h.audit != nil {
			if err := h.audit.Log(
				r.Context(),
				&adminUser.ID,
				adminUser.Role,
				"role_change",
				"user",
				target.ID.String(),
				map[string]any{"role": target.Role},
				map[string]any{"role": newRole, "changed_by": adminUser.ID.String()},
				httpx.ClientIP(r),
			); err != nil {
				return fmt.Errorf("audit role change: %w", err)
			}
		}
		return nil
	}); txErr != nil {
		if errors.Is(txErr, errAdminCapReached) {
			h.respondError(w, r, http.StatusBadRequest, fmt.Sprintf("Maximum number of admins (%d) reached.", maxActiveAdmins), nil)
			return
		}
		if errors.Is(txErr, errLastAdmin) {
			h.respondError(w, r, http.StatusBadRequest, "Cannot remove the last active admin.", nil)
			return
		}
		h.respondError(w, r, http.StatusInternalServerError, "Failed to update member role", txErr)
		return
	}

	if h.notify != nil {
		if qErr := h.notify.SendRoleChangedTarget(r.Context(), target.ID, target.Email, target.FullName, newRole); qErr != nil {
			h.logger.ErrorContext(r.Context(), "failed to queue role change target email", "error", qErr, "user_id", target.ID.String())
		}
		if admins, aErr := h.db.Queries.ListActiveAdmins(r.Context()); aErr == nil {
			for _, a := range admins {
				if a.ID == adminUser.ID || a.ID == target.ID {
					continue
				}
				if qErr := h.notify.SendRoleChangedAdminNotice(r.Context(), a.ID, a.Email, target.FullName, newRole, acting.FullName); qErr != nil {
					h.logger.ErrorContext(r.Context(), "failed to queue role change admin notice", "error", qErr, "admin_id", a.ID.String())
				}
			}
		}
	}

	if r.FormValue("return_to") == "staff" {
		http.Redirect(w, r, "/admin/staff?success=Role+updated", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin/members?success=Role+updated", http.StatusSeeOther)
}
