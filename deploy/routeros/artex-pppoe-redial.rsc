# ARTEX dedicated PPPoE A/B rotation for RouterOS 7.
#
# Existing connections retain a connection mark and therefore stay on the PPP
# session on which they were created. The selector changes only the mark given
# to NEW connections after the candidate PPP has passed its connectivity test.
# The old PPP remains enabled and its 15 minute idle timeout retires it after
# all marked flows drain. Do not FastTrack traffic sourced from 10.255.50.2.
#
# Prerequisites:
# - PPPoE clients: pppoe-artex and pppoe-artex-b
# - compatibility route comment: ARTEX-PPPOE default
# - both clients use a PPP profile with idle-timeout=15m and dial-on-demand=yes
# - srcnat/NAT and the ARTEX forward guard cover both PPP interfaces

:do {
:local productionRoute [/ip/route/find where comment="ARTEX-PPPOE default"]
:if ([:len $productionRoute] = 0) do={ :error "ARTEX production route was not found" }
:local existingScheduler [/system/scheduler/find where name="artex-pppoe-hourly-redial"]
:local schedulerComment "SET_ARTEX_MAINTENANCE_TOKEN_BEFORE_ENABLING"
:local schedulerWasDisabled true
:if ([:len $existingScheduler] > 0) do={
    :set schedulerComment [/system/scheduler/get $existingScheduler comment]
    :if ([/system/scheduler/get $existingScheduler disabled] = false) do={
        :set schedulerWasDisabled false
    }
}
:local initialMark ""
:local oldSelector [/ip/firewall/mangle/find where comment="ARTEX-PPPOE select active for new flows"]
:if ([:len $oldSelector] > 0) do={
    :set initialMark [/ip/firewall/mangle/get $oldSelector new-connection-mark]
}
:if ($initialMark = "") do={
    :local initialGateway [/ip/route/get $productionRoute gateway]
    :if ($initialGateway = "pppoe-artex") do={
        :set initialMark "artex-a"
    } else={
        :if ($initialGateway = "pppoe-artex-b") do={
            :set initialMark "artex-b"
        } else={
            :error ("Unexpected ARTEX PPPoE gateway: " . $initialGateway)
        }
    }
}
:if (($initialMark != "artex-a") && ($initialMark != "artex-b")) do={
    :error ("Unexpected ARTEX flow selector: " . $initialMark)
}

# RouterOS 7.25 only accepts routing marks for tables that predate this
# installer. Keep the existing to-artex/to-artex-test pair fixed to A/B.
/ip/route/set $productionRoute gateway=pppoe-artex routing-table=to-artex
:local testRoute [/ip/route/find where comment="ARTEX-PPPOE test"]
:if ([:len $testRoute] = 0) do={
    /ip/route/add dst-address=0.0.0.0/0 gateway=pppoe-artex-b routing-table=to-artex-test distance=1 comment="ARTEX-PPPOE test"
} else={
    /ip/route/set $testRoute gateway=pppoe-artex-b routing-table=to-artex-test
}
:if ([:len [/ip/route/find where comment="ARTEX-PPPOE blackhole"]] = 0) do={
    /ip/route/add dst-address=0.0.0.0/0 blackhole routing-table=to-artex distance=254 comment="ARTEX-PPPOE blackhole"
}
:if ([:len [/ip/route/find where comment="ARTEX-PPPOE test blackhole"]] = 0) do={
    /ip/route/add dst-address=0.0.0.0/0 blackhole routing-table=to-artex-test distance=254 comment="ARTEX-PPPOE test blackhole"
}

/ip/firewall/mangle/remove [find where comment="ARTEX-PPPOE select active for new flows"]
/ip/firewall/mangle/remove [find where comment="ARTEX-PPPOE route A marked flows"]
/ip/firewall/mangle/remove [find where comment="ARTEX-PPPOE route B marked flows"]
/ip/firewall/mangle/remove [find where comment="ARTEX-PPPOE keep transit local"]
/ip/firewall/mangle/add chain=prerouting src-address=10.255.50.2 dst-address=10.255.50.0/30 action=accept comment="ARTEX-PPPOE keep transit local"
:if ($initialMark = "artex-a") do={
    /ip/firewall/mangle/add chain=prerouting src-address=10.255.50.2 connection-state=new connection-mark=no-mark action=mark-connection new-connection-mark=artex-a passthrough=yes comment="ARTEX-PPPOE select active for new flows"
} else={
    /ip/firewall/mangle/add chain=prerouting src-address=10.255.50.2 connection-state=new connection-mark=no-mark action=mark-connection new-connection-mark=artex-b passthrough=yes comment="ARTEX-PPPOE select active for new flows"
}
/ip/firewall/mangle/add chain=prerouting src-address=10.255.50.2 connection-mark=artex-a action=mark-routing new-routing-mark=to-artex passthrough=no comment="ARTEX-PPPOE route A marked flows"
/ip/firewall/mangle/add chain=prerouting src-address=10.255.50.2 connection-mark=artex-b action=mark-routing new-routing-mark=to-artex-test passthrough=no comment="ARTEX-PPPOE route B marked flows"

# Remove the short-lived tables from early revisions after no mangle rule uses
# them. This is cleanup only; established flows retain their connection marks.
/ip/route/remove [find where comment="ARTEX-PPPOE A marked default"]
/ip/route/remove [find where comment="ARTEX-PPPOE A no-fallback"]
/ip/route/remove [find where comment="ARTEX-PPPOE B marked default"]
/ip/route/remove [find where comment="ARTEX-PPPOE B no-fallback"]
:if ([:len [/routing/table/find where name="to-artex-a"]] > 0) do={ /routing/table/remove [find where name="to-artex-a"] }
:if ([:len [/routing/table/find where name="to-artex-b"]] > 0) do={ /routing/table/remove [find where name="to-artex-b"] }

/system/script/remove [find where name="artex-pppoe-redial-force"]
/system/script/remove [find where name="artex-pppoe-redial-auto"]
/system/script/remove [find where name="artex-pppoe-revalidate"]

/system/script/add name="artex-pppoe-revalidate" policy=read,write,test source={
    /ip/firewall/mangle/set [find where comment="ARTEX-PPPOE keep transit local"] action=accept
    :local selectorId [/ip/firewall/mangle/find where comment="ARTEX-PPPOE select active for new flows"]
    :local installedMark [/ip/firewall/mangle/get $selectorId new-connection-mark]
    :if ($installedMark = "artex-a") do={
        /ip/firewall/mangle/set $selectorId new-connection-mark=artex-a
    } else={
        /ip/firewall/mangle/set $selectorId new-connection-mark=artex-b
    }
    /ip/firewall/mangle/set [find where comment="ARTEX-PPPOE route A marked flows"] new-routing-mark=to-artex
    /ip/firewall/mangle/set [find where comment="ARTEX-PPPOE route B marked flows"] new-routing-mark=to-artex-test
}

/system/script/add name="artex-pppoe-redial-force" policy=read,write,test source={
    :global artexPppoeRedialBusy
    :if ($artexPppoeRedialBusy = true) do={ :error "ARTEX PPPoE redial is already running" }
    :set artexPppoeRedialBusy true

    :local selectorId [/ip/firewall/mangle/find where comment="ARTEX-PPPOE select active for new flows"]
    :local active ""
    :local activeMark ""
    :local candidate ""
    :local candidateMark ""
    :local swapped false

    :onerror err in={
        :if ([:len $selectorId] = 0) do={
            :error "ARTEX flow selector was not found"
        }
        :set activeMark [/ip/firewall/mangle/get $selectorId new-connection-mark]
        :if ($activeMark = "artex-a") do={
            :set active "pppoe-artex"
            :set candidate "pppoe-artex-b"
            :set candidateMark "artex-b"
        } else={
            :if ($activeMark = "artex-b") do={
                :set active "pppoe-artex-b"
                :set candidate "pppoe-artex"
                :set candidateMark "artex-a"
            } else={
                :error ("Unexpected ARTEX flow selector: " . $activeMark)
            }
        }

        :local candidateId [/interface/pppoe-client/find where name=$candidate]
        :if ([:len $candidateId] = 0) do={ :error "ARTEX PPPoE client pair is incomplete" }

        # The first run after installing these rules may still have pre-existing
        # unmarked flows. Let those drain on the compatibility route before its
        # gateway is changed; every connection created after install is marked.
        :local unmarkedFlows 0
        :foreach connectionId in=[/ip/firewall/connection/find where src-address~"10.255.50.2"] do={
            :local existingMark [/ip/firewall/connection/get $connectionId connection-mark]
            :if (([:len $existingMark] = 0) || ($existingMark = "no-mark")) do={
                :set unmarkedFlows ($unmarkedFlows + 1)
            }
        }
        :if ($unmarkedFlows > 0) do={
            :error ("Pre-install ARTEX flows are still unmarked: " . $unmarkedFlows)
        }

        # Never recycle a PPP interface while an established connection still
        # belongs to it. The hourly job may safely retry after those flows end.
        :if ([:len [/ip/firewall/connection/find where connection-mark=$candidateMark]] > 0) do={
            :error ("Candidate still drains established flows: " . $candidateMark)
        }

        /interface/pppoe-client/set $candidateId disabled=yes dial-on-demand=yes
        :delay 1s
        /interface/pppoe-client/set $candidateId disabled=no dial-on-demand=yes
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

        # One selector write is the cutover. Existing conntrack entries keep
        # their old connection marks, while new flows receive candidateMark.
        :if ($candidateMark = "artex-a") do={
            /ip/firewall/mangle/set $selectorId new-connection-mark=artex-a
        } else={
            /ip/firewall/mangle/set $selectorId new-connection-mark=artex-b
        }
        :set swapped true

        :put ("ARTEX_PPPOE_REDIAL_OK old=" . $oldAddress . " new=" . $newAddress . " active=" . $candidate)
    } do={
        :if ($swapped) do={
            :if ($activeMark = "artex-a") do={
                /ip/firewall/mangle/set $selectorId new-connection-mark=artex-a
            } else={
                /ip/firewall/mangle/set $selectorId new-connection-mark=artex-b
            }
        }
        :if ($candidate != "") do={
            :local failedId [/interface/pppoe-client/find where name=$candidate]
            :if (([:len $failedId] > 0) && ([:len [/ip/firewall/connection/find where connection-mark=$candidateMark]] = 0)) do={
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
    :local selectorId [/ip/firewall/mangle/find where comment="ARTEX-PPPOE select active for new flows"]
    :if ([:len $selectorId] = 0) do={ :error "ARTEX flow selector was not found" }
    :local activeMark [/ip/firewall/mangle/get $selectorId new-connection-mark]
    :local active ""
    :if ($activeMark = "artex-a") do={
        :set active "pppoe-artex"
    } else={
        :if ($activeMark = "artex-b") do={ :set active "pppoe-artex-b" } else={ :error ("Unexpected ARTEX flow selector: " . $activeMark) }
    }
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
            /tool/fetch url=$beginURL http-method=post http-header-field=$header http-data="{}" output=none idle-timeout=15s
            :set begun true
            /system/script/run artex-pppoe-redial-force
            /tool/fetch url=$completeURL http-method=post http-header-field=$header http-data="{\"success\":true}" output=none idle-timeout=15s
            :set begun false
        } do={
            :if ($begun) do={
                :onerror cleanupErr in={
                    /tool/fetch url=$completeURL http-method=post http-header-field=$header http-data="{\"success\":false}" output=none idle-timeout=15s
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
    on-event="artex-pppoe-redial-auto" policy=read,write,test comment=$schedulerComment
:if (!$schedulerWasDisabled) do={
    /system/scheduler/enable [find where name="artex-pppoe-hourly-redial"]
}
}

# RouterOS can initially flag mark rules created inside an import scope as
# invalid. A delayed job runs after the import transaction commits and
# revalidates the enum-valued actions without removing connection marks.
:execute { :delay 1s; /system/script/run artex-pppoe-revalidate }

:put "ARTEX PPPoE per-connection A/B redial installed"
