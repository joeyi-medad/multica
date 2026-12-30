"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api } from "@multica/core/api";
import { dingtalkKeys } from "@multica/core/dingtalk";
import { memberListOptions } from "@multica/core/workspace/queries";
import type { DingTalkActorMode, DingTalkInstallation } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { useT } from "../../i18n";

/** Splits a comma-separated field into trimmed, non-empty values. */
function splitList(raw: string): string[] {
  return raw
    .split(",")
    .map((value) => value.trim())
    .filter((value) => value.length > 0);
}

/**
 * Fork-only editor for a DingTalk bot's access policy: who a message runs as
 * ("link your account" vs. a shared service member), and which conversations /
 * senders may trigger it. Backed by
 * PATCH /api/workspaces/:id/dingtalk/installations/:installationId/policy —
 * absent on upstream servers, where the Connect flow never offers it.
 */
export function DingTalkActorPolicyDialog({
  installation,
  open,
  onOpenChange,
}: {
  installation: DingTalkInstallation;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const { t } = useT("settings");
  const qc = useQueryClient();
  const [mode, setMode] = useState<DingTalkActorMode>(
    installation.actor_mode === "service_principal" ? "service_principal" : "legacy",
  );
  const [memberId, setMemberId] = useState(installation.service_member_id ?? "");
  const [chats, setChats] = useState((installation.allowed_chat_ids ?? []).join(", "));
  const [senders, setSenders] = useState((installation.allowed_sender_ids ?? []).join(", "));
  const [saving, setSaving] = useState(false);

  const members = useQuery({
    ...memberListOptions(installation.workspace_id),
    enabled: open && !!installation.workspace_id,
  });
  const humanMembers = (members.data ?? []).filter(
    (member) => member.role !== "guest",
  );

  const save = async () => {
    if (saving) return;
    if (mode === "service_principal" && !memberId.trim()) {
      toast.error(t(($) => $.dingtalk.policy_member_required));
      return;
    }
    setSaving(true);
    try {
      await api.updateDingTalkActorPolicy(installation.workspace_id, installation.id, {
        actor_mode: mode,
        service_member_id: mode === "service_principal" ? memberId.trim() : "",
        allowed_chat_ids: mode === "service_principal" ? splitList(chats) : [],
        allowed_sender_ids: mode === "service_principal" ? splitList(senders) : [],
      });
      await qc.invalidateQueries({
        queryKey: dingtalkKeys.installations(installation.workspace_id),
      });
      toast.success(t(($) => $.dingtalk.policy_saved));
      onOpenChange(false);
    } catch (error) {
      toast.error(
        error instanceof Error ? error.message : t(($) => $.dingtalk.policy_failed),
      );
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!saving) onOpenChange(next);
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t(($) => $.dingtalk.policy_title)}</DialogTitle>
          <DialogDescription>
            {t(($) => $.dingtalk.policy_description)}
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor="dingtalk-policy-mode">
              {t(($) => $.dingtalk.policy_mode_label)}
            </Label>
            <select
              id="dingtalk-policy-mode"
              className="h-9 w-full rounded-md border bg-background px-3 text-body"
              value={mode}
              onChange={(event) =>
                setMode(event.target.value as DingTalkActorMode)
              }
            >
              <option value="legacy">
                {t(($) => $.dingtalk.policy_mode_legacy)}
              </option>
              <option value="service_principal">
                {t(($) => $.dingtalk.policy_mode_service)}
              </option>
            </select>
            <p className="text-caption text-muted-foreground">
              {mode === "legacy"
                ? t(($) => $.dingtalk.policy_mode_legacy_hint)
                : t(($) => $.dingtalk.policy_mode_service_hint)}
            </p>
          </div>
          {mode === "service_principal" ? (
            <>
              <div className="space-y-1.5">
                <Label htmlFor="dingtalk-policy-member">
                  {t(($) => $.dingtalk.policy_service_member_label)}
                </Label>
                <select
                  id="dingtalk-policy-member"
                  className="h-9 w-full rounded-md border bg-background px-3 text-body"
                  value={memberId}
                  onChange={(event) => setMemberId(event.target.value)}
                >
                  <option value="">
                    {t(($) => $.dingtalk.policy_service_member_placeholder)}
                  </option>
                  {humanMembers.map((member) => (
                    <option key={member.user_id} value={member.user_id}>
                      {member.name || member.email}
                    </option>
                  ))}
                </select>
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.dingtalk.policy_service_member_hint)}
                </p>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="dingtalk-policy-chats">
                  {t(($) => $.dingtalk.policy_chat_ids_label)}
                </Label>
                <Input
                  id="dingtalk-policy-chats"
                  value={chats}
                  placeholder="cid…, *"
                  onChange={(event) => setChats(event.target.value)}
                />
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.dingtalk.policy_chat_ids_hint)}
                </p>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="dingtalk-policy-senders">
                  {t(($) => $.dingtalk.policy_sender_ids_label)}
                </Label>
                <Input
                  id="dingtalk-policy-senders"
                  value={senders}
                  placeholder="manager1234, ..."
                  onChange={(event) => setSenders(event.target.value)}
                />
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.dingtalk.policy_sender_ids_hint)}
                </p>
              </div>
            </>
          ) : null}
        </div>
        <DialogFooter>
          <Button
            variant="outline"
            disabled={saving}
            onClick={() => onOpenChange(false)}
          >
            {t(($) => $.lark.install_close)}
          </Button>
          <Button disabled={saving} onClick={() => void save()}>
            {t(($) => $.dingtalk.policy_save)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}