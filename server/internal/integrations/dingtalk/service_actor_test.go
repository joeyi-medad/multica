package dingtalk

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/integrations/channel/engine"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func installationWithConfig(raw string) engine.ResolvedInstallation {
	return engine.ResolvedInstallation{
		Platform: db.ChannelInstallation{Config: []byte(raw)},
	}
}

func TestActorPolicyDefaultsToLegacy(t *testing.T) {
	t.Setenv(envActorMode, "")
	t.Setenv(envServiceMember, "")

	for name, inst := range map[string]engine.ResolvedInstallation{
		"empty config":  installationWithConfig(""),
		"no actor mode": installationWithConfig(`{"app_id":"ding123"}`),
		"malformed":     installationWithConfig(`{`),
		"no platform":   {},
	} {
		if got := actorPolicyFor(inst).Mode; got != ActorModeLegacy {
			t.Errorf("%s: mode = %q, want %q", name, got, ActorModeLegacy)
		}
	}
}

func TestActorPolicyFromConfigBlob(t *testing.T) {
	t.Setenv(envActorMode, "")

	policy := actorPolicyFor(installationWithConfig(`{
		"app_id": "ding123",
		"actor_mode": "service_principal",
		"service_member_id": "11111111-1111-1111-1111-111111111111",
		"allowed_chat_ids": ["cid-a", "cid-b"],
		"allowed_sender_ids": ["staff-1"]
	}`))

	if policy.Mode != ActorModeServicePrincipal {
		t.Fatalf("mode = %q, want %q", policy.Mode, ActorModeServicePrincipal)
	}
	if policy.ServiceMemberID != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("service member = %q", policy.ServiceMemberID)
	}
	if _, ok := policy.AllowedChatIDs["cid-b"]; !ok {
		t.Errorf("allowed chats = %v, want cid-b present", policy.AllowedChatIDs)
	}
	if _, ok := policy.AllowedSenderIDs["staff-1"]; !ok {
		t.Errorf("allowed senders = %v, want staff-1 present", policy.AllowedSenderIDs)
	}
}

func TestActorPolicyEnvFallback(t *testing.T) {
	t.Setenv(envActorMode, ActorModeServicePrincipal)
	t.Setenv(envServiceMember, "22222222-2222-2222-2222-222222222222")
	t.Setenv(envAllowedChats, "cid-x, cid-y")
	t.Setenv(envAllowedSenders, "")

	policy := actorPolicyFor(installationWithConfig(`{"app_id":"ding123"}`))

	if policy.Mode != ActorModeServicePrincipal {
		t.Fatalf("mode = %q", policy.Mode)
	}
	if policy.ServiceMemberID != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("service member = %q", policy.ServiceMemberID)
	}
	if _, ok := policy.AllowedChatIDs["cid-y"]; !ok {
		t.Errorf("allowed chats = %v, want cid-y present", policy.AllowedChatIDs)
	}
	if len(policy.AllowedSenderIDs) != 0 {
		t.Errorf("allowed senders = %v, want empty (anyone in an approved chat)", policy.AllowedSenderIDs)
	}
}

func TestConversationAllowed(t *testing.T) {
	policy := actorPolicy{
		Mode:           ActorModeServicePrincipal,
		AllowedChatIDs: toSet([]string{"cid-listed"}),
	}

	group := func(chatID string) channel.InboundMessage {
		return channel.InboundMessage{Source: channel.Source{ChatType: channel.ChatTypeGroup, ChatID: chatID}}
	}
	direct := channel.InboundMessage{Source: channel.Source{ChatType: channel.ChatTypeP2P, ChatID: "staff-1"}}

	if !policy.conversationAllowed(group("cid-listed")) {
		t.Error("listed group should be allowed")
	}
	if policy.conversationAllowed(group("cid-unlisted")) {
		t.Error("unlisted group must be denied")
	}
	if !policy.conversationAllowed(direct) {
		t.Error("direct messages are allowed without a group entry")
	}
	if (actorPolicy{}).conversationAllowed(group("cid-listed")) {
		t.Error("empty allowlist must deny every group")
	}
}

func TestSenderAllowed(t *testing.T) {
	open := actorPolicy{}
	if !open.senderAllowed(channel.InboundMessage{Source: channel.Source{SenderID: "anyone"}}) {
		t.Error("empty sender allowlist should admit anyone in an approved conversation")
	}

	restricted := actorPolicy{AllowedSenderIDs: toSet([]string{"staff-1"})}
	if !restricted.senderAllowed(channel.InboundMessage{Source: channel.Source{SenderID: "staff-1"}}) {
		t.Error("listed sender should be allowed")
	}
	if restricted.senderAllowed(channel.InboundMessage{Source: channel.Source{SenderID: "staff-2"}}) {
		t.Error("unlisted sender must be denied")
	}
}
