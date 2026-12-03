package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
)

// App is the `iac` command. The zero value of each optional field selects the
// production behaviour; tests replace them.
type App struct {
	Stdin          io.Reader // `iac login --from -` and the `iac mcp` transport
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Version        string

	HTTPClient  *http.Client           // nil: a default client
	Tokens      TokenSource            // nil: IAC_TOKEN, then the host's sign-in
	OpenBrowser func(url string) error // nil: the OS's URL opener
	RunCommand  CommandRunner          // nil: run the program (gcloud)
	Endpoints   IdentityEndpoints      // zero: the identity providers' public endpoints
	Checker     SourceChecker          // nil: sourcecheck.Check
	Locator     Locator                // nil: package locate
	Limits      bundle.Limits          // zero: bundle.DefaultLimits()

	RetryDelay    time.Duration // zero: 1 s
	IdleTimeout   time.Duration // zero: 60 s (the server sends keep-alives every 15 s)
	MaxReconnects int           // zero: 10
	ResultWait    time.Duration // zero: 30 s; how long to wait for a result after the status event
	MCPWaitLimit  time.Duration // zero: 15 min; how long the MCP plan tool waits before returning run IDs to poll

	now   func() time.Time                           // nil: time.Now
	sleep func(context.Context, time.Duration) error // nil: a real wait

	tokensMu    sync.Mutex
	hostSources map[string]TokenSource
	cacheMu     sync.Mutex
	cache       *tokenCache
}

const usage = `iac: speculative OpenTofu/Terragrunt plans of your working tree.

Usage:
  iac login [API_URL] [--from FILE|-] [--device] [--agent]
  iac plan [DIR] [--all] [--fast] [--workspace W] [--json]
  iac drift [DIR] [--refresh-only | --full] [--revision SHA] [--remote R] [--branch B] [--workspace W] [--no-unit-list] [--json]
  iac generate [DIR] [--out FILE] [--workspace W] [--json]
  iac check [DIR]
  iac attach RUN_ID [--json]
  iac status RUN_ID [--json]
  iac result RUN_ID [--json]
  iac units [DIR | --revision SHA [--workspace W]]
  iac whoami [--json]
  iac mcp
  iac version

Configuration: IAC_API_URL, or api_url in ~/.config/iac/config.toml, which
iac login --from FILE writes from the deploy's login_config output.
Sign-in: iac login. IAC_TOKEN, when set, is used instead.

Exit codes: 0 no changes, 2 changes, 1 run error, 3 denied by a check,
4 authentication or authorization failure, 5 usage or local validation error,
130 interrupted (the run keeps going; iac attach RUN_ID resumes it).
`

// Run executes one command and returns the process exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	a.defaults()
	if len(args) == 0 {
		fmt.Fprint(a.Stderr, usage)
		return ExitUsage
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "version", "--version":
		fmt.Fprintf(a.Stdout, "iac %s (%s/%s)\n", a.Version, runtime.GOOS, runtime.GOARCH)
		return ExitNoChanges
	case "help", "-h", "--help":
		fmt.Fprint(a.Stdout, usage)
		return ExitNoChanges
	case "whoami":
		err = a.cmdWhoami(ctx, rest)
	case "check":
		err = a.cmdCheck(ctx, rest)
	case "plan":
		err = a.cmdPlan(ctx, rest)
	case "attach":
		err = a.cmdAttach(ctx, rest)
	case "status":
		err = a.cmdStatus(ctx, rest)
	case "result":
		err = a.cmdResult(ctx, rest)
	case "units":
		err = a.cmdUnits(ctx, rest)
	case "login":
		err = a.cmdLogin(ctx, rest)
	case "mcp":
		err = a.cmdMCP(ctx, rest)
	case "generate":
		err = a.cmdGenerate(ctx, rest)
	case "drift":
		err = a.cmdDrift(ctx, rest)
	default:
		err = usageErrorf("unknown command %q; run `iac help`", cmd)
	}
	err = a.interruption(ctx, cmd, err)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// `iac <command> --help`: there is one usage text for every command.
			fmt.Fprint(a.Stdout, usage)
			return ExitNoChanges
		}
		if !errors.Is(err, errSilent) {
			fmt.Fprintf(a.Stderr, "iac %s: %s\n", cmd, sanitize(err.Error()))
			a.printFindings(err)
		}
	}
	return codeOf(err)
}

// errSilent marks an error whose message has already been printed.
var errSilent = errors.New("already reported")

func (a *App) defaults() {
	if a.Stdin == nil {
		a.Stdin = os.Stdin
	}
	if a.OpenBrowser == nil {
		a.OpenBrowser = openBrowser
	}
	if a.RunCommand == nil {
		a.RunCommand = execCommand
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.sleep == nil {
		a.sleep = realSleep
	}
	if a.Stdout == nil {
		a.Stdout = os.Stdout
	}
	if a.Stderr == nil {
		a.Stderr = os.Stderr
	}
	if a.Getenv == nil {
		a.Getenv = os.Getenv
	}
	if a.Version == "" {
		a.Version = "dev"
	}
	if a.Checker == nil {
		a.Checker = defaultChecker{}
	}
	if a.Locator == nil {
		a.Locator = defaultLocator{}
	}
	if a.Limits == (bundle.Limits{}) {
		a.Limits = bundle.DefaultLimits()
	}
	if a.RetryDelay == 0 {
		a.RetryDelay = time.Second
	}
	if a.IdleTimeout == 0 {
		a.IdleTimeout = 60 * time.Second
	}
	if a.MaxReconnects == 0 {
		a.MaxReconnects = 10
	}
	if a.ResultWait == 0 {
		a.ResultWait = 30 * time.Second
	}
}

func (a *App) config() (Config, error) {
	cfg, err := LoadConfig(a.Getenv)
	if err != nil {
		return cfg, withCode(ExitUsage, err)
	}
	return cfg, nil
}

// client builds an API client from the configuration.
func (a *App) client(cfg Config) (*Client, error) {
	return a.clientAs(cfg, false, "iac/"+a.Version)
}

// clientAs builds an API client. agent selects the local agent's sign-in.
func (a *App) clientAs(cfg Config, agent bool, userAgent string) (*Client, error) {
	base, err := cfg.apiBase()
	if err != nil {
		return nil, err
	}
	tokens := a.Tokens
	if tokens == nil {
		tokens = a.tokenSource(cfg, agent)
	}
	return NewClient(base, tokens, a.HTTPClient, userAgent)
}

func (a *App) streamOpts() streamOpts {
	return streamOpts{RetryDelay: a.RetryDelay, IdleTimeout: a.IdleTimeout, MaxReconnects: a.MaxReconnects}
}

// parseFlags parses flags that may come before or after positional arguments, so
// `iac plan ./dir --all` and `iac plan --all ./dir` both work.
func parseFlags(fs *flag.FlagSet, args []string, maxPos int) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageErrorf("%v", err)
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		if args[0] == "--" {
			pos = append(pos, args[1:]...)
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if len(pos) > maxPos {
		return nil, usageErrorf("unexpected arguments: %s", strings.Join(pos[maxPos:], " "))
	}
	return pos, nil
}

func newFlags(name string) *flag.FlagSet {
	return flag.NewFlagSet(name, flag.ContinueOnError)
}

func (a *App) warn(format string, args ...any) {
	fmt.Fprintf(a.Stderr, "iac: "+format+"\n", args...)
}
