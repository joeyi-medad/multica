package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/integrations/channel/engine"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// This file is the login-free DingTalk actor: instead of requiring every
// coworker to link a Multica account, an approved conversation runs as a
// workspace service member. The trust model mirrors Hermes' DingTalk plugin —
// an allowlist of conversations (and optionally of people) replaces the
// per-user login — while Multica keeps ownership of the runs and their
// permissions.
//
// The policy lives in the installation's config blob (per bot). For a
// self-hosting checkout that has not grown an admin UI for it yet, the same
// values can be supplied once through the environment and apply to every
// DingTalk installation on the deployment.

const (
	// ActorModeLegacy is the upstream behaviour: the sender must have linked
	// their Multica account, or they get a binding link.
	ActorModeLegacy = "legacy"
	// ActorModeServicePrincipal runs approved senders as a service member.
	ActorModeServicePrincipal = "service_principal"
)

// wildcardID allows every value of a list. It exists because an empty
// allowlist cannot mean "all" for groups without also approving a bot that was
// dropped into a random group — so "all" must be written down explicitly.
const wildcardID = "*"

const (
	envActorMode      = "MULTICA_DINGTALK_ACTOR_MODE"
	envServiceMember  = "MULTICA_DINGTALK_SERVICE_MEMBER_ID"
	envAllowedChats   = "MULTICA_DINGTALK_ALLOWED_CHAT_IDS"
	envAllowedSenders = "MULTICA_DINGTALK_ALLOWED_SENDER_IDS"
)

// actorPolicy is the effective access policy for one installation: the config
// blob wins, the environment fills in whatever the blob left empty.
type actorPolicy struct {
	Mode             string
	ServiceMemberID  string
	AllowedChatIDs   map[string]struct{}
	AllowedSenderIDs map[string]struct{}
}

// actorPolicyFor resolves the policy for an installation. A malformed blob is
// treated as "legacy" rather than as an error: an unreadable policy must fail
// closed to the behaviour every existing bot already has.
func actorPolicyFor(inst engine.ResolvedInstallation) actorPolicy {
	var cfg installConfig
	if raw, ok := installationConfig(inst); ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			slog.Error("dingtalk: installation config is not valid JSON, using legacy actor mode",
				"installation_id", util.UUIDToString(inst.ID), "error", err)
		}
	}

	policy := actorPolicy{
		Mode:            strings.TrimSpace(cfg.ActorMode),
		ServiceMemberID: strings.TrimSpace(cfg.ServiceMemberID),
	}
	if policy.Mode == "" {
		policy.Mode = strings.TrimSpace(os.Getenv(envActorMode))
	}
	if policy.Mode == "" {
		policy.Mode = ActorModeLegacy
	}
	if policy.ServiceMemberID == "" {
		policy.ServiceMemberID = strings.TrimSpace(os.Getenv(envServiceMember))
	}

	chats := cfg.AllowedChatIDs
	if len(chats) == 0 {
		chats = splitList(os.Getenv(envAllowedChats))
	}
	policy.AllowedChatIDs = toSet(chats)

	senders := cfg.AllowedSenderIDs
	if len(senders) == 0 {
		senders = splitList(os.Getenv(envAllowedSenders))
	}
	policy.AllowedSenderIDs = toSet(senders)

	return policy
}

// installationConfig digs the raw config blob out of the opaque installation
// value the resolver set stashed on the message route.
func installationConfig(inst engine.ResolvedInstallation) ([]byte, bool) {
	switch v := inst.Platform.(type) {
	case db.ChannelInstallation:
		return v.Config, true
	case *db.ChannelInstallation:
		if v == nil {
			return nil, false
		}
		return v.Config, true
	default:
		return nil, false
	}
}

// conversationAllowed reports whether this message may run under the service
// principal. Direct messages need no allowlist entry — reaching the bot in a DM
// already means the sender is a member of the DingTalk organisation that owns
// the app. Group chats must be listed explicitly, so adding the bot to a random
// group does not silently open an execution path.
func (p actorPolicy) conversationAllowed(msg channel.InboundMessage) bool {
	if msg.Source.ChatType != channel.ChatTypeGroup {
		return true
	}
	// "*" approves every group the bot is added to, which is the explicit way to
	// say "empty is not all" without listing ids one by one. It widens the
	// execution surface to any group an org admin puts the bot in, so it stays
	// opt-in rather than the default for an empty list.
	if _, all := p.AllowedChatIDs[wildcardID]; all {
		return true
	}
	_, ok := p.AllowedChatIDs[msg.Source.ChatID]
	return ok
}

func (p actorPolicy) senderAllowed(msg channel.InboundMessage) bool {
	if len(p.AllowedSenderIDs) == 0 {
		return true
	}
	if _, all := p.AllowedSenderIDs[wildcardID]; all {
		return true
	}
	_, ok := p.AllowedSenderIDs[msg.Source.SenderID]
	return ok
}

// resolveServicePrincipal maps an unbound sender to the workspace service
// member. It is only reached in service_principal mode; every refusal returns
// ErrSenderNotMember, which the router drops silently (a 1:1 reply is not worth
// confirming that an unlisted group reached a bot).
func (r *identityResolver) resolveServicePrincipal(ctx context.Context, inst engine.ResolvedInstallation, msg channel.InboundMessage, policy actorPolicy) (engine.ResolvedIdentity, error) {
	userID, err := util.ParseUUID(policy.ServiceMemberID)
	if err != nil || !userID.Valid {
		slog.Error("dingtalk: service_principal mode without a usable service_member_id; denying message",
			"installation_id", util.UUIDToString(inst.ID), "value", policy.ServiceMemberID)
		return engine.ResolvedIdentity{}, engine.ErrSenderNotMember
	}
	if !policy.conversationAllowed(msg) {
		slog.Info("dingtalk: dropping message from a conversation that is not allowlisted",
			"installation_id", util.UUIDToString(inst.ID),
			"chat_id", msg.Source.ChatID, "chat_type", string(msg.Source.ChatType))
		return engine.ResolvedIdentity{}, engine.ErrSenderNotMember
	}
	if !policy.senderAllowed(msg) {
		slog.Info("dingtalk: dropping message from a sender outside the allowlist",
			"installation_id", util.UUIDToString(inst.ID), "sender", msg.Source.SenderID)
		return engine.ResolvedIdentity{}, engine.ErrSenderNotMember
	}

	// The service member must still be a member of this workspace: deleting the
	// membership is the switch that turns every bot off.
	if _, err := r.q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      userID,
		WorkspaceID: inst.WorkspaceID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Error("dingtalk: service member is not a member of the workspace",
				"installation_id", util.UUIDToString(inst.ID),
				"workspace_id", util.UUIDToString(inst.WorkspaceID), "service_member_id", policy.ServiceMemberID)
			return engine.ResolvedIdentity{}, engine.ErrSenderNotMember
		}
		return engine.ResolvedIdentity{}, err
	}

	// The run executes as the service member; this line is what keeps the real
	// person recoverable until attribution is persisted on the run itself.
	slog.Info("dingtalk: running as workspace service member",
		"installation_id", util.UUIDToString(inst.ID),
		"service_member_id", util.UUIDToString(userID),
		"sender", msg.Source.SenderID,
		"sender_stable", msg.Source.SenderStableID,
		"chat_id", msg.Source.ChatID,
		"chat_type", string(msg.Source.ChatType),
		"message_id", msg.MessageID)

	return engine.ResolvedIdentity{UserID: userID}, nil
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func toSet(values []string) map[string]struct{} {
	if len(values) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			set[v] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}
