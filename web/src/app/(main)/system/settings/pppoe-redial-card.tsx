"use client";

import { useMutation, useQuery } from "@tanstack/react-query";
import { KeyRoundIcon, RefreshCwIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { t } from "@/i18n";
import { api } from "@/lib/api";

export function PPPoERedialCard() {
  const status = useQuery({ queryKey: ["settings", "pppoe-redial"], queryFn: api.pppoeRedialStatus });

  const redial = useMutation({
    mutationFn: api.redialPPPoE,
    onSuccess: (value) => {
      toast.success(t("PPPoE rotated from {old} to {new}", { old: value.result.old_ip, new: value.result.new_ip }));
      if (value.forced_after_timeout) {
        toast.warning(t("One or more agent turns exceeded the 30-second safe boundary and were resumed cleanly."));
      }
    },
    onError: (error: Error) => toast.error(t("PPPoE redial failed: {error}", { error: error.message })),
  });

  const configured = status.data?.configured === true;
  return (
    <Card className="mb-4 break-inside-avoid md:mb-6" data-testid="pppoe-redial-settings">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <RefreshCwIcon className="size-4" />
          {t("Dedicated ARTEX PPPoE")}
        </CardTitle>
        <CardDescription>
          {t(
            "Redial uses an A/B make-before-break cutover: RouterOS connects and tests the candidate first, then swaps the ARTEX route. A failed candidate is never promoted.",
          )}
          <br />
          {t(
            "Automatic rotation runs hourly only while the current session is active. The 15-minute idle shutdown remains authoritative and is never woken by the scheduler.",
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {status.isError && <p className="text-destructive text-sm">{t("Could not load PPPoE redial status")}</p>}
        {status.data && (
          <div className="rounded-md border px-3 py-2 text-muted-foreground text-xs">
            {configured
              ? t("Router {router} · hourly rotation · idle timeout {minutes} minutes", {
                  router: status.data.router,
                  minutes: status.data.idle_timeout_min,
                })
              : t("PPPoE redial is not configured on the ARTEX server")}
          </div>
        )}

        <div className="flex items-start gap-2 rounded-md border px-3 py-2 text-muted-foreground text-xs">
          <KeyRoundIcon className="mt-0.5 size-4 shrink-0" />
          <span>
            {t(
              "The dedicated RouterOS key is stored as a root-only server secret. It is never sent to the browser or mounted into agent workers.",
            )}
          </span>
        </div>

        <Button disabled={!configured || redial.isPending} onClick={() => redial.mutate()}>
          {redial.isPending ? t("Redialing safely…") : t("Redial ARTEX now")}
        </Button>
      </CardContent>
    </Card>
  );
}
