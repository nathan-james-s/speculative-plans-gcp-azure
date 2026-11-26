package permcheck

import (
	"strings"
	"testing"
)

const (
	planA  = "plan-a"
	planB  = "plan-b"
	dev    = "dev-1"
	apiMI  = "api-identity"
	apiApp = "api-app"
)

var (
	locA = Location{Store: "ststate", Container: "tfstate", Prefix: "payments-dev/"}
	locB = Location{Store: "ststate", Container: "tfstate", Prefix: "network-prod/"}
)

// good is the inventory of a correct deployment: the grants modules/azure-workspace
// makes, expressed host-neutrally.
func good() Inventory {
	return Inventory{
		Host: "test",
		Workspaces: []Workspace{
			{Name: "payments-dev", PlanPrincipal: planA, Locations: []Location{locA}, Secrets: []string{"db"}},
			{Name: "network-prod", PlanPrincipal: planB, Locations: []Location{locB}},
		},
		WarmRunners:        []WarmRunner{{Workspace: "payments-dev", Name: "wr-payments-dev", Principals: []string{planA}}},
		Callers:            []string{dev},
		PlatformPrincipals: []string{apiMI, apiApp},
		AllowedIssuers:     []string{"https://accounts.google.com"},
		Grants: []Grant{
			{Principal: planA, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindState, Location: locA}, Access: Access{Read: true, List: true}},
			{Principal: planB, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindState, Location: locB}, Access: Access{Read: true, List: true}},
			{Principal: planA, Role: "runner blob", Resource: Resource{Kind: KindPlatform, Paths: []string{"ws/payments-dev/"}}, Access: Access{Read: true}},
			{Principal: planA, Role: "runner blob", Resource: Resource{Kind: KindPlatform, Paths: []string{"ws/payments-dev/runs/*/out/*"}}, Access: Access{Create: true}},
			{Principal: planA, Role: "Message Processor", Resource: Resource{Kind: KindQueue, Workspace: "payments-dev"}, Access: Access{Read: true, Consume: true}},
			{Principal: planA, Role: "Secrets User", Resource: Resource{Kind: KindSecret, Name: "db"}, Access: Access{Read: true}},
			{Principal: planA, Role: "Reader", Resource: Resource{Kind: KindOther, ID: "/subscriptions/x/resourceGroups/workload"}, Access: Access{}},
			{Principal: apiMI, Role: "Storage Table Data Contributor", Resource: Resource{Kind: KindRecords}, Access: Access{Read: true, Write: true}},
		},
		Credentials: []Credential{
			{Principal: planB, Kind: "federated", Issuer: "https://accounts.google.com", Subject: "x"},
		},
	}
}

func TestGoodDeploymentHasNoFindings(t *testing.T) {
	if f := Check(good()); len(f) != 0 {
		t.Fatalf("findings on a correct deployment: %v", f)
	}
}

// Each case breaks one rule the way a drifted deployment would, and the check
// must name it.
func TestEachDriftIsFound(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mod   func(*Inventory)
		rule  string
		words string
	}{
		{"plan identity gets blob write on its state", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Storage Blob Data Contributor", Resource: Resource{Kind: KindState, Location: locA}, Access: Access{Read: true, Write: true, Lock: true}})
		}, RulePlanLock, "lock"},
		{"plan identity gets write without lock", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "custom", Resource: Resource{Kind: KindState, Location: locA}, Access: Access{Create: true}})
		}, RulePlanWrite, "write state"},
		{"plan identity reads the whole container", func(i *Inventory) {
			i.Grants[0].Resource.Location.Prefix = ""
		}, RuleCrossWorkspace, "network-prod"},
		{"plan identity reads another workspace's prefix", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindState, Location: locB}, Access: Access{Read: true}})
		}, RuleCrossWorkspace, "network-prod"},
		{"plan identity reads unregistered state", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindState, Location: Location{Store: "elsewhere", Container: "c"}}, Access: Access{Read: true}})
		}, RuleCrossWorkspace, "not one of its workspace's locations"},
		{"plan identity reads the record store", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Storage Table Data Reader", Resource: Resource{Kind: KindRecords}, Access: Access{Read: true}})
		}, RuleRunnerRecords, "record store"},
		{"plan identity reads shared uploads", func(i *Inventory) {
			i.Grants[2].Resource.Paths = []string{"ws/payments-dev/", "content/"}
		}, RuleRunnerRecords, "outside ws/payments-dev/"},
		{"plan identity reads every platform object", func(i *Inventory) {
			i.Grants[2].Resource.Paths = nil
		}, RuleRunnerRecords, "every object"},
		{"plan identity creates outside its output", func(i *Inventory) {
			i.Grants[3].Resource.Paths = []string{"ws/payments-dev/runs/*"}
		}, RulePlanWrite, "outside its runs' output"},
		{"plan identity overwrites output", func(i *Inventory) {
			i.Grants[3].Access.Write = true
		}, RulePlanWrite, "overwrite or delete"},
		{"plan identity reads an unmapped secret", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Secrets User", Resource: Resource{Kind: KindSecret, Name: "other"}, Access: Access{Read: true}})
		}, RuleCrossWorkspace, "secret other"},
		{"plan identity reads the whole vault", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Secrets User", Resource: Resource{Kind: KindSecret}, Access: Access{Read: true}})
		}, RuleCrossWorkspace, "whole secret store"},
		{"plan identity is Contributor somewhere", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Contributor", Resource: Resource{Kind: KindOther, ID: "/subscriptions/x"}, Access: Access{Write: true}})
		}, RulePlanWrite, "Contributor"},
		{"plan identity can assign roles", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "User Access Administrator", Resource: Resource{Kind: KindOther, ID: "/subscriptions/x"}, Access: Access{Admin: true}})
		}, RulePlanWrite, "access control"},
		{"plan identity takes another workspace's messages", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: planA, Role: "Message Processor", Resource: Resource{Kind: KindQueue, Workspace: "network-prod"}, Access: Access{Consume: true}})
		}, RuleCrossWorkspace, "another workspace's queue"},
		{"caller reads state", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: dev, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindState, Location: locA}, Access: Access{Read: true}})
		}, RuleCallerAccess, "state"},
		{"caller reads a secret", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: dev, Role: "Secrets User", Resource: Resource{Kind: KindSecret, Name: "db"}, Access: Access{Read: true}})
		}, RuleCallerAccess, "secret"},
		{"caller reads platform storage", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: dev, Role: "Storage Blob Data Reader", Resource: Resource{Kind: KindPlatform}, Access: Access{Read: true}})
		}, RuleCallerAccess, "platform-storage"},
		{"caller sends to a queue", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: dev, Role: "Message Sender", Resource: Resource{Kind: KindQueue}, Access: Access{Create: true}})
		}, RuleCallerAccess, "queue"},
		{"caller is Owner", func(i *Inventory) {
			i.Grants = append(i.Grants, Grant{Principal: dev, Role: "Owner", Resource: Resource{Kind: KindOther, ID: "/subscriptions/x"}, Access: Access{Admin: true, Write: true}})
		}, RuleCallerAccess, "access control"},
		{"API application has a client secret", func(i *Inventory) {
			i.Credentials = append(i.Credentials, Credential{Principal: apiApp, Kind: "password", Detail: "added 2026-01-01"})
		}, RuleCredential, "password"},
		{"plan identity trusts a stray issuer", func(i *Inventory) {
			i.Credentials = append(i.Credentials, Credential{Principal: planA, Kind: "federated", Issuer: "https://attacker.example", Subject: "s"})
		}, RuleCredential, "attacker.example"},
		{"workspace without a plan identity", func(i *Inventory) {
			i.Workspaces[1].PlanPrincipal = ""
		}, RuleUnknownPlan, "network-prod"},
		{"warm runner runs as another workspace's plan identity", func(i *Inventory) {
			i.WarmRunners[0].Principals = []string{planB}
		}, RuleWarmIdentity, "plan-b"},
		{"warm runner has a second identity", func(i *Inventory) {
			i.WarmRunners[0].Principals = []string{planA, apiMI}
		}, RuleWarmIdentity, "api-identity"},
		{"warm runner has no identity", func(i *Inventory) {
			i.WarmRunners[0].Principals = nil
		}, RuleWarmIdentity, "wr-payments-dev"},
		{"warm runner of an unknown workspace", func(i *Inventory) {
			i.WarmRunners = append(i.WarmRunners, WarmRunner{Workspace: "elsewhere", Name: "wr-elsewhere", Principals: []string{planA}})
		}, RuleWarmIdentity, "elsewhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := good()
			tc.mod(&inv)
			found := false
			for _, f := range Check(inv) {
				if f.Rule == tc.rule && strings.Contains(f.String(), tc.words) {
					found = true
				}
			}
			if !found {
				t.Errorf("no %s finding mentioning %q: %v", tc.rule, tc.words, Check(inv))
			}
		})
	}
}

// A federated credential on an identity that is not the platform's (a test
// identity, a workload's own identity) is not this check's business.
func TestCredentialsOfOtherPrincipalsAreIgnored(t *testing.T) {
	inv := good()
	inv.Credentials = append(inv.Credentials, Credential{Principal: "someone-else", Kind: "password"})
	if f := Check(inv); len(f) != 0 {
		t.Fatalf("findings: %v", f)
	}
}

func TestPatternWithin(t *testing.T) {
	for _, tc := range []struct {
		p, want string
		ok      bool
	}{
		{"ws/a/", "ws/a/", true},
		{"ws/a/runs/", "ws/a/", true},
		{"ws/", "ws/a/", false},
		{"ws/ab/", "ws/a/", false}, // another workspace whose name starts the same
		{"content/", "ws/a/", false},
		{"ws/a/runs/*/out/*", "ws/a/runs/*/out/*", true},
		{"ws/a/runs/*/out/x*", "ws/a/runs/*/out/*", true},
		{"ws/a/runs/*", "ws/a/runs/*/out/*", false},
		{"ws/*/runs/*/out/*", "ws/a/runs/*/out/*", false},
		{"ws/a/runs/*/out/*", "ws/a/", true},
	} {
		if got := patternWithin(tc.p, tc.want); got != tc.ok {
			t.Errorf("patternWithin(%q, %q) = %v, want %v", tc.p, tc.want, got, tc.ok)
		}
	}
}
