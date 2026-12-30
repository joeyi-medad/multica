package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ErrInvalidActorPolicy is returned when an access-policy edit would not be
// understood by the resolver: an unknown mode, a missing service member, or an
// edit against an installation that is no longer live.
var ErrInvalidActorPolicy = errors.New("dingtalk: invalid actor policy")

// ActorPolicyPatch is the editable subset of the installation config. Only the
// four fields the UI owns are carried; credentials and routing keys are never
// part of an edit, so a policy save cannot disturb the Stream connection.
type ActorPolicyPatch struct {
	ActorMode        string
	ServiceMemberID  string
	AllowedChatIDs   []string
	AllowedSenderIDs []string
}

// ActorPolicyView is the read shape the settings UI renders. Legacy mode
// reports empty allowlists so the form starts clean.
type ActorPolicyView struct {
	ActorMode        string
	ServiceMemberID  string
	AllowedChatIDs   []string
	AllowedSenderIDs []string
}

// ActorPolicyFromConfig reads the policy out of a stored config blob. It is
// deliberately tolerant: an unreadable blob reports legacy mode rather than an
// error, so a corrupt row cannot break the settings list.
func ActorPolicyFromConfig(raw []byte) ActorPolicyView {
	view := ActorPolicyView{ActorMode: ActorModeLegacy}
	if len(raw) == 0 {
		return view
	}
	var cfg installConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return view
	}
	mode := strings.TrimSpace(cfg.ActorMode)
	if mode == "" {
		mode = ActorModeLegacy
	}
	view.ActorMode = mode
	view.ServiceMemberID = strings.TrimSpace(cfg.ServiceMemberID)
	if mode == ActorModeServicePrincipal {
		view.AllowedChatIDs = cfg.AllowedChatIDs
		view.AllowedSenderIDs = cfg.AllowedSenderIDs
	}
	return view
}

// UpdateActorPolicy rewrites the policy fields of one installation and leaves
// every other config key (app_id, robot_code, app_secret_encrypted) untouched.
// It reuses the install upsert so the (channel_type, app_id) routing index stays
// authoritative — the same row is rewritten, never re-created.
func (s *InstallService) UpdateActorPolicy(
	ctx context.Context,
	id, workspaceID pgtype.UUID,
	patch ActorPolicyPatch,
) (db.ChannelInstallation, error) {
	inst, err := s.GetInWorkspace(ctx, id, workspaceID)
	if err != nil {
		return db.ChannelInstallation{}, err
	}
	if inst.Status != "active" {
		return db.ChannelInstallation{}, fmt.Errorf("%w: installation is not active", ErrInvalidActorPolicy)
	}

	cfg := installConfig{}
	if len(inst.Config) > 0 {
		if err := json.Unmarshal(inst.Config, &cfg); err != nil {
			return db.ChannelInstallation{}, fmt.Errorf("decode dingtalk installation config: %w", err)
		}
	}

	mode := strings.TrimSpace(patch.ActorMode)
	if mode == "" {
		mode = ActorModeLegacy
	}
	switch mode {
	case ActorModeLegacy:
		// Clearing the allowlists on the way out of service mode keeps a later
		// switch back from silently reusing a stale approved-conversation list.
		cfg.ServiceMemberID = ""
		cfg.AllowedChatIDs = nil
		cfg.AllowedSenderIDs = nil
	case ActorModeServicePrincipal:
		memberID := strings.TrimSpace(patch.ServiceMemberID)
		if memberID == "" {
			return db.ChannelInstallation{}, fmt.Errorf("%w: service_principal mode requires a service member", ErrInvalidActorPolicy)
		}
		if _, parseErr := util.ParseUUID(memberID); parseErr != nil {
			return db.ChannelInstallation{}, fmt.Errorf("%w: service member is not a user id", ErrInvalidActorPolicy)
		}
		cfg.ServiceMemberID = memberID
		cfg.AllowedChatIDs = normalizeIDs(patch.AllowedChatIDs)
		cfg.AllowedSenderIDs = normalizeIDs(patch.AllowedSenderIDs)
	default:
		return db.ChannelInstallation{}, fmt.Errorf("%w: unknown mode %q", ErrInvalidActorPolicy, mode)
	}
	cfg.ActorMode = mode

	raw, err := json.Marshal(cfg)
	if err != nil {
		return db.ChannelInstallation{}, fmt.Errorf("encode dingtalk installation config: %w", err)
	}

	return s.q.UpsertChannelInstallation(ctx, db.UpsertChannelInstallationParams{
		WorkspaceID:     inst.WorkspaceID,
		AgentID:         inst.AgentID,
		ChannelType:     inst.ChannelType,
		Config:          raw,
		InstallerUserID: inst.InstallerUserID,
	})
}

// normalizeIDs trims, drops empties and de-duplicates while preserving the
// operator's order, so the form round-trips what was typed.
func normalizeIDs(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}