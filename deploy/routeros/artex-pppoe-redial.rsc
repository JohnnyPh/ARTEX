# ARTEX dedicated PPPoE A/B rotation for RouterOS 7.
#
# Prerequisites:
# - PPPoE clients: pppoe-artex and pppoe-artex-b
# - route comment: ARTEX-PPPOE default
# - both clients use a PPP profile with idle-timeout=15m
# - NAT covers both clients
# - the ARTEX forward guard permits interface list ARTEX-PPPOE-EGRESS
#
# The force script dials and tests the inactive client before changing the
# production route. The auto wrapper deliberately skips when the current
# client is not running, so the hourly scheduler never wakes an idle session.

/system/script/remove [find where name="artex-pppoe-redial-force"]
/system/script/remove [find where name="artex-pppoe-redial-auto"]

/system/script/add name="artex-pppoe-redial-force" policy=read,write,test source={
    :global artexPppoeRedialBusy
    :if ($artexPppoeRedialBusy = true) do={ :error "ARTEX PPPoE redial is already running" }
    :set artexPppoeRedialBusy true

    :local routeId [/ip/route/find where comment="ARTEX-PPPOE default"]
    :local active ""
    :local candidate ""
    :local swapped false

    :onerror err in={
        :if ([:len $routeId] = 0) do={ :error "ARTEX production route was not found" }
        :set active [/ip/route/get $routeId gateway]
        :if ($active = "pppoe-artex") do={
            :set candidate "pppoe-artex-b"
        } else={
            :if ($active = "pppoe-artex-b") do={
                :set candidate "pppoe-artex"
            } else={
                :error ("Unexpected ARTEX PPPoE gateway: " . $active)
            }
        }

        :local candidateId [/interface/pppoe-client/find where name=$candidate]
        :local activeId [/interface/pppoe-client/find where name=$active]
        :if (([:len $candidateId] = 0) || ([:len $activeId] = 0)) do={
            :error "ARTEX PPPoE client pair is incomplete"
        }

        # Reset and establish the inactive side without touching production.
        /interface/pppoe-client/set $candidateId disabled=yes dial-on-demand=yes
        :delay 1s
        /interface/pppoe-client/set $candidateId disabled=no dial-on-demand=yes

        # A routed probe bound to the candidate generates the demand packet, so
        # RouterOS establishes the standby while it is already in its final
        # on-demand mode. No post-swap mode change or reconnect is needed.
        :local initialReplies [/ping address=1.1.1.1 count=3 interval=500ms interface=$candidate]

        :local connected false
        :for i from=1 to=25 do={
            :if ([/interface/get $candidateId running]) do={
                :set connected true
                :set i 25
            } else={
                :delay 1s
            }
        }
        :if (!$connected) do={ :error ("Candidate did not connect: " . $candidate) }

        :local replies [/ping address=1.1.1.1 count=3 interval=500ms interface=$candidate]
        :if ($replies = 0) do={ :error ("Candidate connectivity test failed: " . $candidate) }

        :local oldAddress ""
        :local newAddress ""
        :local oldAddressId [/ip/address/find where interface=$active]
        :local newAddressId [/ip/address/find where interface=$candidate]
        :if ([:len $oldAddressId] > 0) do={ :set oldAddress [/ip/address/get $oldAddressId address] }
        :if ([:len $newAddressId] > 0) do={ :set newAddress [/ip/address/get $newAddressId address] }

        # Both PPP interfaces are already covered by the interface-list guard
        # and NAT, so the production cutover is one route write.
        /ip/route/set $routeId gateway=$candidate
        :set swapped true
        /ip/firewall/connection/remove [find where src-address~"10.255.50.2"]
        :delay 1s
        /interface/pppoe-client/set $activeId disabled=yes dial-on-demand=yes

        :put ("ARTEX_PPPOE_REDIAL_OK old=" . $oldAddress . " new=" . $newAddress . " active=" . $candidate)
    } do={
        :if ($swapped) do={
            /ip/route/set $routeId gateway=$active
            /ip/firewall/connection/remove [find where src-address~"10.255.50.2"]
        }
        :if ($candidate != "") do={
            :local failedId [/interface/pppoe-client/find where name=$candidate]
            :if ([:len $failedId] > 0) do={
                /interface/pppoe-client/set $failedId disabled=yes dial-on-demand=yes
            }
        }
        :set artexPppoeRedialBusy false
        :log error ("ARTEX PPPoE redial failed: " . $err)
        :error $err
    }

    :set artexPppoeRedialBusy false
}

/system/script/add name="artex-pppoe-redial-auto" policy=read,write,test source={
    :local routeId [/ip/route/find where comment="ARTEX-PPPOE default"]
    :if ([:len $routeId] = 0) do={ :error "ARTEX production route was not found" }
    :local active [/ip/route/get $routeId gateway]
    :local activeId [/interface/pppoe-client/find where name=$active]
    :if ([:len $activeId] = 0) do={ :error ("Unexpected ARTEX PPPoE gateway: " . $active) }

    :if (![/interface/get $activeId running]) do={
        :log info "ARTEX PPPoE hourly redial skipped: active session is idle"
        :put "ARTEX_PPPOE_REDIAL_SKIPPED_IDLE"
    } else={
        :local schedulerId [/system/scheduler/find where name="artex-pppoe-hourly-redial"]
        :local token [/system/scheduler/get $schedulerId comment]
        :if ([:len $token] < 32) do={ :error "ARTEX maintenance token is not configured" }
        :local header ("X-ARTEX-Maintenance-Token: " . $token)
        :local beginURL "http://192.168.50.4:8787/api/internal/pppoe-redial/begin"
        :local completeURL "http://192.168.50.4:8787/api/internal/pppoe-redial/complete"
        :local begun false

        :onerror err in={
            /tool/fetch url=$beginURL http-method=post http-header-field=$header http-data="{}" output=none idle-timeout=45s
            :set begun true
            /system/script/run artex-pppoe-redial-force
            /tool/fetch url=$completeURL http-method=post http-header-field=$header http-data="{\"success\":true}" output=none idle-timeout=45s
            :set begun false
        } do={
            :if ($begun) do={
                :onerror cleanupErr in={
                    /tool/fetch url=$completeURL http-method=post http-header-field=$header http-data="{\"success\":false}" output=none idle-timeout=45s
                } do={
                    :log error ("ARTEX PPPoE maintenance release failed: " . $cleanupErr)
                }
            }
            :log error ("ARTEX PPPoE hourly redial failed: " . $err)
            :error $err
        }
    }
}

/system/scheduler/remove [find where name="artex-pppoe-hourly-redial"]
/system/scheduler/add name="artex-pppoe-hourly-redial" start-time=00:00:00 interval=1h disabled=yes \
    on-event="artex-pppoe-redial-auto" policy=read,write,test comment="SET_ARTEX_MAINTENANCE_TOKEN_BEFORE_ENABLING"

:put "ARTEX PPPoE A/B redial scripts installed"
