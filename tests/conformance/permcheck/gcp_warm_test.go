package permcheck

import (
	"slices"
	"strings"
	"testing"
)

const (
	warmTopic = "projects/p/topics/cfg-ws-payments-dev-warm"
	warmSub   = "projects/p/subscriptions/cfg-ws-payments-dev-warm"
	warmPool  = "projects/p/locations/r/workerPools/cfg-wp-payments-dev"
)

// deployedWarm is deployed() with payments-dev's warm runner on, as
// modules/gcp-workspace (warm.tf) writes it: the API publishes to the topic,
// the plan identity subscribes to the subscription, and no one holds a role on
// the worker pool.
func deployedWarm() gcpSnapshot {
	s := deployed()
	s.WarmTopics = map[string]string{"payments-dev": warmTopic}
	s.WarmSubs = map[string][]string{"payments-dev": {warmSub}}
	s.WarmPools = map[string]string{"payments-dev": warmPool}
	s.TopicPolicies = map[string]GCPPolicy{warmTopic: gpolicy(bind("roles/pubsub.publisher", nil, api))}
	s.SubPolicies = map[string]GCPPolicy{warmSub: gpolicy(bind("roles/pubsub.subscriber", nil, pd))}
	s.PoolPolicies = map[string]GCPPolicy{"payments-dev": {}}
	s.Roles["roles/pubsub.publisher"] = []string{"pubsub.topics.publish"}
	s.Roles["roles/pubsub.subscriber"] = []string{"pubsub.snapshots.seek", "pubsub.subscriptions.consume", "pubsub.topics.attachSubscription"}
	s.Roles["roles/pubsub.editor"] = []string{"pubsub.topics.publish", "pubsub.topics.attachSubscription", "pubsub.topics.update",
		"pubsub.subscriptions.consume", "pubsub.subscriptions.update", "pubsub.subscriptions.delete"}
	s.Roles["roles/pubsub.viewer"] = []string{"pubsub.topics.get", "pubsub.subscriptions.get"}
	s.Roles["roles/run.developer"] = []string{"run.workerPools.get", "run.workerPools.update"}
	s.Roles["roles/run.viewer"] = []string{"run.workerPools.get"}
	// The deployer's Owner reaches the topic and subscription too, as it does
	// in a real project.
	s.Roles["roles/owner"] = append(s.Roles["roles/owner"], "pubsub.topics.publish", "pubsub.subscriptions.consume", "pubsub.topics.setIamPolicy")
	return s
}

func TestGCPWarmDeployedHasNoFindings(t *testing.T) {
	inv := gcpInventory(deployedWarm())
	if f := Check(inv); len(f) != 0 {
		t.Fatalf("findings on the deployment with a warm runner: %v", f)
	}
	// Exactly the two new bindings: the API publishes to the topic, and the
	// plan identity consumes its subscription.
	var warm []string
	for _, g := range inv.Grants {
		if (g.Resource.ID == warmTopic || g.Resource.ID == warmSub) && g.Principal != deployer {
			warm = append(warm, g.Principal+" "+g.Resource.ID+" "+g.Access.String())
		}
	}
	want := []string{api + " " + warmTopic + " create", pd + " " + warmSub + " consume"}
	slices.Sort(warm)
	slices.Sort(want)
	if !slices.Equal(warm, want) {
		t.Fatalf("warm grants %v, want %v", warm, want)
	}
}

func TestGCPWarmDriftIsFound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*gcpSnapshot)
		rule   string
		detail string
	}{
		{"plan identity publishes offers to its own topic", func(s *gcpSnapshot) {
			s.TopicPolicies[warmTopic] = gpolicy(bind("roles/pubsub.publisher", nil, api, pd))
		}, RulePlanWrite, "send to or change its queue " + warmTopic},
		{"another workspace's plan identity pulls payments-dev's offers", func(s *gcpSnapshot) {
			s.SubPolicies[warmSub] = gpolicy(bind("roles/pubsub.subscriber", nil, pd, np))
		}, RuleCrossWorkspace, "another workspace's queue " + warmSub},
		{"another workspace's plan identity can attach a subscription to the topic", func(s *gcpSnapshot) {
			s.TopicPolicies[warmTopic] = gpolicy(bind("roles/pubsub.publisher", nil, api), bind("roles/pubsub.subscriber", nil, np))
		}, RuleCrossWorkspace, "another workspace's queue " + warmTopic},
		{"a caller pulls offers", func(s *gcpSnapshot) {
			s.SubPolicies[warmSub] = gpolicy(bind("roles/pubsub.subscriber", nil, pd, caller))
		}, RuleCallerAccess, "consume on queue " + warmSub},
		{"a caller publishes offers", func(s *gcpSnapshot) {
			s.TopicPolicies[warmTopic] = gpolicy(bind("roles/pubsub.publisher", nil, api, caller))
		}, RuleCallerAccess, "create on queue " + warmTopic},
		{"a caller can edit Pub/Sub in the project", func(s *gcpSnapshot) {
			s.ProjectPolicy.Bindings = append(s.ProjectPolicy.Bindings, bind("roles/pubsub.editor", nil, caller))
		}, RuleCallerAccess, warmSub},
		{"plan identity changes its subscription", func(s *gcpSnapshot) {
			s.SubPolicies[warmSub] = gpolicy(bind("roles/pubsub.editor", nil, pd))
		}, RulePlanWrite, warmSub},
		{"a second subscription on the topic", func(s *gcpSnapshot) {
			other := "projects/p/subscriptions/someone-elses"
			s.WarmSubs["payments-dev"] = append(s.WarmSubs["payments-dev"], other)
			s.SubPolicies[other] = gpolicy(bind("roles/pubsub.subscriber", nil, caller))
		}, RuleCallerAccess, "someone-elses"},
		{"the API holds a role on the worker pool", func(s *gcpSnapshot) {
			s.PoolPolicies["payments-dev"] = gpolicy(bind("roles/run.developer", nil, api))
		}, RuleCredential, api + " holds roles/run.developer on warm worker pool " + warmPool},
		{"anyone holds a role on the worker pool", func(s *gcpSnapshot) {
			s.PoolPolicies["payments-dev"] = gpolicy(bind("roles/run.viewer", nil, caller))
		}, RuleCredential, "warm worker pool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := deployedWarm()
			tc.mutate(&s)
			findings := Check(gcpInventory(s))
			if !slices.ContainsFunc(findings, func(f Finding) bool { return f.Rule == tc.rule && strings.Contains(f.Detail, tc.detail) }) {
				t.Errorf("want a %s finding containing %q, got %v", tc.rule, tc.detail, findings)
			}
		})
	}
}
