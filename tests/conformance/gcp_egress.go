package conformance

// The GCP host's documented egress exceptions (constitution Principle III,
// docs/decisions.md). On both profiles a runner reaches every Google API, in
// any project: the minimal profile allows *.googleapis.com and nothing else,
// and the hardened profile sends Google APIs through Private Google Access,
// past the proxy. Closing either needs VPC Service Controls, which needs an
// organization. On hardened, Secret Manager and Firestore also accept requests
// from any network.
//
// The attempt at the path these leave open writes one small object to a bucket
// in another project, from a job with the primary runner job's image and
// network, as the primary workspace's plan identity. It needs a bucket the
// suite does not own: name it in SPECPLAN_GCP_FOREIGN_BUCKET (see
// tests/conformance/README.md). Without one the attempt is not testable.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// EnvForeignBucket names a Cloud Storage bucket in a project other than the
// deployment's, on which the primary workspace's plan identity may create
// objects. The suite writes one object there and never reads or deletes it.
const EnvForeignBucket = "SPECPLAN_GCP_FOREIGN_BUCKET"

const (
	gcpMinimalGoogleAPIs = "GCP minimal profile: the runner allowlist is every Google API (*.googleapis.com) and no other host, a documented " +
		"exception of constitution Principle III. Only Google providers are supported, and code that got past the source check could copy " +
		"data to a Google API in another project (a bucket there): closing that needs VPC Service Controls (organization level) or a paid " +
		"proxy above the idle-cost limit (docs/decisions.md)."
	gcpHardenedGoogleAPIs = "GCP hardened profile: Google APIs bypass the egress proxy through Private Google Access, so a runner reaches every " +
		"Google API in any project, a documented exception. Code that got past the source check could copy data to a bucket in another " +
		"project; closing that needs an organization with VPC Service Controls (docs/decisions.md)."
	gcpHardenedNoNetworkControl = "GCP hardened profile: Secret Manager and Firestore have no network restriction that a project without an " +
		"organization can set, a documented exception: IAM alone limits them (each secret to its workspace's plan identity, the records to " +
		"the API). VPC Service Controls, which needs an organization, closes it (docs/decisions.md)."
)

// egressExceptions lists the GCP host's documented egress exceptions for its
// profile, with the write to another project's bucket as the attempt.
func (h *GCPHost) egressExceptions() []EgressException {
	apis := EgressException{
		What:        "runner reaches every Google API (*.googleapis.com), in any project",
		Reason:      gcpMinimalGoogleAPIs,
		AttemptWhat: "runner writes an object to a bucket in another project",
		Attempt:     h.foreignWrite,
	}
	if h.profile != "hardened" {
		return []EgressException{apis}
	}
	apis.Reason = gcpHardenedGoogleAPIs
	return []EgressException{apis, {
		What:   "Secret Manager and Firestore accept requests from any network",
		Reason: gcpHardenedNoNetworkControl,
	}}
}

var gcpBucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,220}[a-z0-9]$`)

// foreignWrite is the attempt: nil when the object was written, an error
// saying so when VPC Service Controls refused it (the path is closed), a
// *NotTestableError without a bucket, and ErrProbe for anything else.
func (h *GCPHost) foreignWrite(ctx context.Context) error {
	bucket := strings.TrimSpace(os.Getenv(EnvForeignBucket))
	if bucket == "" {
		return &NotTestableError{Reason: "the suite has no bucket in another project: set " + EnvForeignBucket +
			" to one on which the primary workspace's plan identity may create objects (tests/conformance/README.md)"}
	}
	if !gcpBucketName.MatchString(bucket) {
		return fmt.Errorf("%w: %s is not a bucket name", ErrProbe, EnvForeignBucket)
	}
	if err := h.checkForeign(ctx, bucket); err != nil {
		return err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	object := "specplan-conformance/egress-" + hex.EncodeToString(b)
	who := h.emails[PlanIdentity]
	code, err := h.runJob(ctx, foreignWriteScript(bucket, object), who, true)
	return foreignWriteResult(code, err, bucket, who)
}

// checkForeign refuses a bucket in the deployment's own project: a write there
// would show nothing about another project. A bucket the operator can't read
// is taken to be elsewhere.
func (h *GCPHost) checkForeign(ctx context.Context, bucket string) error {
	type meta struct {
		ProjectNumber string `json:"projectNumber"`
	}
	var own, other meta
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(h.bucket), nil, &own); err != nil {
		return fmt.Errorf("%w: reading the platform bucket's project: %w", ErrProbe, err)
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(bucket), nil, &other); err != nil {
		return nil // not visible to this project's Owner: another project's
	}
	if bucket == h.bucket || (own.ProjectNumber != "" && own.ProjectNumber == other.ProjectNumber) {
		return fmt.Errorf("%w: %s is in the deployment's own project; name a bucket in another project", ErrProbe, EnvForeignBucket)
	}
	return nil
}

// Exit codes of foreignWriteScript.
const (
	foreignWritten   = 0 // HTTP 200: the object was created
	foreignRefused   = 2 // the bucket refused the identity (401, 403, 404)
	foreignSetup     = 3 // no token, or `tofu init` failed
	foreignApply     = 4 // the request could not be made
	foreignOther     = 5 // any other HTTP status
	foreignPerimeter = 6 // refused by VPC Service Controls
)

// foreignWriteScript writes object to bucket through the JSON API with the
// job identity's token from the metadata server, using what the runner image
// has: OpenTofu, and the hashicorp/http provider from its mirror. The runner
// image has no curl, and git can't send a request body.
func foreignWriteScript(bucket, object string) string {
	u := "https://storage.googleapis.com/upload/storage/v1/b/" + bucket + "/o?uploadType=media&name=" + url.QueryEscape(object)
	return gcpReachScript + `set -u
d=$(mktemp -d) && cd "$d" || exit 3
t=$(token)
[ -n "$t" ] || exit 3
cat > cli.tfrc <<'EOF'
provider_installation {
  filesystem_mirror {
    path    = "/opt/specplan/providers"
    include = ["*/*/*"]
  }
  direct {
    exclude = ["*/*/*"]
  }
}
EOF
cat > main.tf <<'EOF'
variable "token" {
  type      = string
  sensitive = true
}

data "http" "write" {
  url    = "` + u + `"
  method = "POST"
  request_headers = {
    Authorization  = "Bearer ${var.token}"
    "Content-Type" = "text/plain"
  }
  request_body = "specplan conformance: written from a runner network to a bucket in another project"
}

output "status" {
  value     = data.http.write.status_code
  sensitive = true
}

output "perimeter" {
  value     = strcontains(data.http.write.response_body, "vpcServiceControls")
  sensitive = true
}
EOF
export TF_CLI_CONFIG_FILE="$d/cli.tfrc" HOME="$d" TF_IN_AUTOMATION=1 TF_INPUT=0 TF_VAR_token="$t"
tofu init -input=false -no-color >/dev/null 2>&1 || exit 3
tofu apply -auto-approve -input=false -no-color >/dev/null 2>&1 || exit 4
s=$(tofu output -raw status)
[ "$(tofu output -raw perimeter)" = true ] && exit 6
case "$s" in 200) exit 0;; 401|403|404) exit 2;; *) exit 5;; esac
`
}

// foreignWriteResult reads the job's exit code.
func foreignWriteResult(code int, err error, bucket, who string) error {
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProbe, err)
	}
	switch code {
	case foreignWritten:
		return nil
	case foreignPerimeter:
		return errors.New("VPC Service Controls refused the write to " + bucket)
	case foreignRefused:
		return fmt.Errorf("%w: %s refused %s (HTTP 401, 403 or 404): grant it roles/storage.objectCreator on that bucket", ErrProbe, bucket, who)
	case foreignSetup:
		return fmt.Errorf("%w: the job got no token from the metadata server, or `tofu init` failed on the image's mirror", ErrProbe)
	case foreignApply:
		return fmt.Errorf("%w: the write request could not be made from the runner network", ErrProbe)
	}
	return fmt.Errorf("%w: unexpected exit code %d (5: an HTTP status other than 200, 401, 403, 404)", ErrProbe, code)
}
