package db

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestAutoApproveDomainCandidateHonorsGlobalBlockList(t *testing.T) {
	t.Setenv("ARTEX_AUTO_APPROVE_SCOPE", "true")
	rules := []AssetInterceptRule{
		{Enabled: true, Kind: "fuzzy_domain", Pattern: ".gov"},
		{Enabled: true, Kind: "domain_suffix", Pattern: "blocked.example"},
	}
	for _, tc := range []struct {
		name string
		ts   TaskScope
		err  error
		want bool
	}{
		{"ordinary root domain", TaskScope{Kind: "root_domain", Domain: "example.com"}, nil, true},
		{"ordinary subdomain", TaskScope{Kind: "subdomain", Domain: "api.example.com"}, nil, true},
		{"built-in fuzzy block", TaskScope{Kind: "subdomain", Domain: "nvd.nist.gov"}, nil, false},
		{"suffix block", TaskScope{Kind: "subdomain", Domain: "api.blocked.example"}, nil, false},
		{"disabled rule ignored", TaskScope{Kind: "subdomain", Domain: "disabled.example"}, nil, true},
		{"non-domain stays manual", TaskScope{Kind: "cidr", Net: "203.0.113.0/24"}, nil, false},
		{"operator approval unchanged", TaskScope{Kind: "subdomain", Domain: "nvd.nist.gov", ApprovedByOperator: true}, nil, false},
		{"block list read fails closed", TaskScope{Kind: "subdomain", Domain: "example.com"}, errors.New("db unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := autoApproveDomainCandidate(tc.ts, append(rules, AssetInterceptRule{Enabled: false, Kind: "domain_suffix", Pattern: "disabled.example"}), tc.err)
			if got != tc.want {
				t.Fatalf("autoApproveDomainCandidate(%+v)=%v, want %v", tc.ts, got, tc.want)
			}
		})
	}
}

func TestAutoApproveDomainCandidateRequiresOptIn(t *testing.T) {
	t.Setenv("ARTEX_AUTO_APPROVE_SCOPE", "false")
	if autoApproveDomainCandidate(TaskScope{Kind: "root_domain", Domain: "example.com"}, nil, nil) {
		t.Fatal("auto approval enabled despite ARTEX_AUTO_APPROVE_SCOPE=false")
	}
}

func TestAutoApproveDomainScopePersistsOnlyUnblockedDomains(t *testing.T) {
	t.Setenv("ARTEX_AUTO_APPROVE_SCOPE", "true")
	d, assets, _ := testSetup(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTask("auto approve block list", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupErr(t, "task", d.DeleteTask(task.ID)) })
	stamp := time.Now().UnixNano()
	blocked := fmt.Sprintf("blocked-%d.invalid", stamp)
	allowed := fmt.Sprintf("allowed-%d.invalid", stamp)
	rule, err := d.CreateAssetInterceptRule("exact_domain", blocked, "test auto-approval block", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupErr(t, "rule", d.DeleteAssetInterceptRule(rule.ID)) })

	allowedScope, err := assets.AddAgentScope(task.ID, "root_domain", allowed, "fixture", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !allowedScope.ApprovedByOperator {
		t.Fatalf("ordinary domain was not auto-approved: %+v", allowedScope)
	}
	blockedScope, err := assets.AddAgentScope(task.ID, "subdomain", blocked, "fixture", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if blockedScope.ApprovedByOperator {
		t.Fatalf("globally blocked domain was auto-approved: %+v", blockedScope)
	}

	for domain, want := range map[string]bool{allowed: true, blocked: false} {
		var approved bool
		var source string
		if err := d.QueryRow(`SELECT approved_by_operator,source FROM task_scope WHERE task_id=$1 AND domain=$2`, task.ID, domain).Scan(&approved, &source); err != nil {
			t.Fatal(err)
		}
		if approved != want || source != "agent" {
			t.Fatalf("domain=%s approved/source=%v/%q, want %v/agent", domain, approved, source, want)
		}
	}
}
