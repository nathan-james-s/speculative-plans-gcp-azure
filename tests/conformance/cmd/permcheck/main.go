// Command permcheck is the permission drift check (FR-048). It reads a live
// deployment's identities, permissions, and credentials and exits non-zero if
// any plan identity can write, lock, or read across workspaces, any runner
// identity can reach the shared records, any caller can reach state or secrets
// directly, or any platform identity has a key, client secret, or unexpected
// federated credential. The rules are in package permcheck; this command picks
// the host's collector.
//
//	permcheck -host azure -outputs deploy-outputs.json
//	permcheck -host azure -subscription <id> -resource-group rg-specplan -app-ids <api>,<cli>,<agent>
//
// Azure credentials: -credential env uses ARM_CLIENT_ID and ARM_TENANT_ID with
// ARM_CLIENT_SECRET or ARM_OIDC_TOKEN; -credential azcli uses the Azure CLI's
// signed-in account (as after azure/login in a workflow). It needs Reader on
// the subscription and must own (or be able to read) the platform's Entra
// applications.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("permcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "azure", "host kind: azure or gcp")
	outputs := fs.String("outputs", "", "file with `terraform output -json` of the host root")
	subscription := fs.String("subscription", getenv("ARM_SUBSCRIPTION_ID"), "Azure subscription ID")
	resourceGroup := fs.String("resource-group", "", "the platform's resource group (default: from -outputs)")
	appIDs := fs.String("app-ids", "", "comma-separated client IDs of the API, CLI, and agent applications (default: from -outputs)")
	credKind := fs.String("credential", "env", "Azure credential: env or azcli")
	project := fs.String("project", "", "GCP project ID (default: from -outputs)")
	region := fs.String("region", "", "GCP region (default: from -outputs)")
	name := fs.String("name", "", "the GCP deployment's name prefix (default: from -outputs)")
	asJSON := fs.Bool("json", false, "print findings as JSON")
	var issuers listFlag
	fs.Var(&issuers, "allow-issuer", "a federated credential issuer (Azure) or workload identity pool (GCP) the deployment configures on purpose (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	switch *host {
	case "azure":
	case "gcp":
		cfg := permcheck.GCPConfig{Project: *project, Region: *region, Name: *name, AllowedIssuers: issuers}
		inv, err := collectGCP(ctx, getenv, *outputs, cfg)
		if err != nil {
			fmt.Fprintf(stderr, "permcheck: %v\n", err)
			return 2
		}
		return report(inv, *asJSON, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "permcheck: host %q has no collector in this build\n", *host)
		return 2
	}
	cfg := permcheck.AzureConfig{Subscription: *subscription, ResourceGroup: *resourceGroup, AllowedIssuers: issuers}
	if *appIDs != "" {
		cfg.AppClientIDs = strings.Split(*appIDs, ",")
	}
	if *outputs != "" {
		if err := fromOutputs(*outputs, &cfg); err != nil {
			fmt.Fprintf(stderr, "permcheck: %v\n", err)
			return 2
		}
	}
	if cfg.Subscription == "" || cfg.ResourceGroup == "" || len(cfg.AppClientIDs) == 0 {
		fmt.Fprintln(stderr, "permcheck: the subscription, resource group, and application IDs are required")
		return 2
	}
	cred, err := credential(*credKind, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "permcheck: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	inv, err := permcheck.CollectAzure(ctx, &permcheck.AzureREST{Cred: cred}, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "permcheck: collecting permissions: %v\n", err)
		return 2
	}
	return report(inv, *asJSON, stdout, stderr)
}

// report prints the findings and returns the exit code: 0 for none, 1 for any.
func report(inv permcheck.Inventory, asJSON bool, stdout, stderr io.Writer) int {
	findings := permcheck.Check(inv)
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(findings)
	} else {
		fmt.Fprintf(stdout, "checked %d workspaces, %d callers, %d grants, %d credentials\n",
			len(inv.Workspaces), len(inv.Callers), len(inv.Grants), len(inv.Credentials))
		for _, f := range findings {
			fmt.Fprintln(stdout, f)
		}
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "permcheck: %d finding(s)\n", len(findings))
		return 1
	}
	fmt.Fprintln(stdout, "no findings")
	return 0
}

// fromOutputs fills cfg from deploy/azure's outputs.
func fromOutputs(path string, cfg *permcheck.AzureConfig) error {
	data, err := os.ReadFile(path) // #nosec G304 -- a path the operator names
	if err != nil {
		return err
	}
	var out struct {
		ResourceGroupName struct {
			Value string `json:"value"`
		} `json:"resource_group_name"`
		LoginConfig struct {
			Value struct {
				ClientID      string `json:"client_id"`
				AgentClientID string `json:"agent_client_id"`
				Scope         string `json:"scope"`
			} `json:"value"`
		} `json:"login_config"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if cfg.ResourceGroup == "" {
		cfg.ResourceGroup = out.ResourceGroupName.Value
	}
	if len(cfg.AppClientIDs) == 0 {
		api := strings.TrimPrefix(strings.Split(out.LoginConfig.Value.Scope, "/access_as_user")[0], "api://")
		if api == "" {
			return errors.New("login_config.scope does not name the API application")
		}
		cfg.AppClientIDs = []string{api, out.LoginConfig.Value.ClientID, out.LoginConfig.Value.AgentClientID}
	}
	return nil
}

// credential never falls back to a chain: the identity the check runs as is
// always the one asked for.
func credential(kind string, getenv func(string) string) (azcore.TokenCredential, error) {
	switch kind {
	case "azcli":
		return azidentity.NewAzureCLICredential(nil)
	case "env":
		tenant, client := getenv("ARM_TENANT_ID"), getenv("ARM_CLIENT_ID")
		if tenant == "" || client == "" {
			return nil, errors.New("-credential env needs ARM_TENANT_ID and ARM_CLIENT_ID")
		}
		if s := getenv("ARM_CLIENT_SECRET"); s != "" {
			return azidentity.NewClientSecretCredential(tenant, client, s, nil)
		}
		if tok := getenv("ARM_OIDC_TOKEN"); tok != "" {
			return azidentity.NewClientAssertionCredential(tenant, client, func(context.Context) (string, error) { return tok, nil }, nil)
		}
		return nil, errors.New("-credential env needs ARM_CLIENT_SECRET or ARM_OIDC_TOKEN")
	}
	return nil, fmt.Errorf("unknown -credential %q", kind)
}
