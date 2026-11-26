package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Bundles are recorded per principal, so one caller can't use or list another's
// bundle by guessing its digest, and so is possession of uploaded content:
//
//	bundles  <PrincipalKey(principal)>~<bundle digest>        -> model.Bundle
//	dedupe   own~<PrincipalKey(principal)>~<content digest>  -> possession
//
// Content is stored once, deduplicated under model.ContentKey, readable only by the
// API (research.md R29). Whether a caller may use stored content is per principal:
// a possession record is written only after the caller has sent that content and
// it matched its digest. The server answers "missing" and builds a run's files
// from the caller's own possession records, never from what the shared store
// holds, so a caller can't learn that content uploaded by anyone else exists, and
// can't use content it never sent by naming its digest. Possession records live in
// the dedupe kind, beside the run dedupe keys (hex digests) and service-pool slots
// ("slot~"), so the bundles kind holds only bundles.
func bundleKey(principal, digest string) string {
	return authz.PrincipalKey(principal) + "~" + digest
}

func possessionKey(principal, contentDigest string) string {
	return "own~" + authz.PrincipalKey(principal) + "~" + contentDigest
}

// possession records that a principal has uploaded one piece of content.
type possession struct {
	Digest    string    `json:"digest"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

const maxSourceField = 512

// requireAssignment refuses a caller with no workspace assignment at all before
// any route but /v1/whoami reads its body or touches a record (the contract: "a
// caller with no workspace assignment gets 403 on every operation except
// /v1/whoami"). Such a caller may hold a valid token (on the GCP host any Google
// account can get one) but may not use the platform, so it must not learn
// whether content is stored, nor store any, nor which state locations are
// onboarded. The refusal of this signed-in caller is audited, within the cap on
// stored refusals of callers with no assignment (refusals.go).
func (s *Server) requireAssignment(w http.ResponseWriter, r *http.Request, c authz.Caller) bool {
	if c.HasAssignment() {
		return true
	}
	s.auditCallerRefusal(r.Context(), c, apierr.CheckAuthorization)
	s.log.WarnContext(r.Context(), "unassigned caller refused", "method", r.Method, "path", r.URL.Path, "principal", c.Principal)
	s.problem(w, r, apierr.New(apierr.CheckAuthorization, "Not assigned to any workspace",
		"You are signed in but not assigned to any workspace, so you can't use the platform beyond whoami. Ask a platform admin to assign you to a workspace."))
	return false
}

// requireAssignmentOrAdmin is requireAssignment for the routes admins use to
// read runs (listing, status, events, result): an admin counts as assigned
// there, with or without an assignment of its own.
func (s *Server) requireAssignmentOrAdmin(w http.ResponseWriter, r *http.Request, c authz.Caller) bool {
	if c.Admin {
		return true
	}
	return s.requireAssignment(w, r, c)
}

// PostV1Bundles validates a manifest and answers with the content the server lacks.
func (s *Server) PostV1Bundles(w http.ResponseWriter, r *http.Request, _ gen.PostV1BundlesParams) {
	c := callerFrom(r)
	if !s.requireAssignment(w, r, c) {
		return
	}
	var body gen.BundleManifest
	if err := decodeJSON(r, &body); err != nil {
		s.problem(w, r, err)
		return
	}
	m := make([]model.ManifestEntry, len(body.Files))
	for i, f := range body.Files {
		m[i] = model.ManifestEntry{Path: f.Path, Size: int64(f.Size), Digest: f.Digest}
	}
	if err := bundle.ValidateManifest(m, s.limits); err != nil {
		s.problem(w, r, bundle.Problem(err))
		return
	}
	var src model.BundleSource
	if body.Source != nil {
		if body.Source.Remote != nil {
			src.Remote = *body.Source.Remote
		}
		if body.Source.Revision != nil {
			src.Revision = *body.Source.Revision
		}
		if body.Source.Dirty != nil {
			src.Dirty = *body.Source.Dirty
		}
		if len(src.Remote) > maxSourceField || len(src.Revision) > maxSourceField {
			s.problem(w, r, invalid("source.remote and source.revision must be at most 512 bytes."))
			return
		}
		// A remote that is a path on the uploader's machine is never recorded
		// (an older CLI sends one), and credentials are stripped from a URL. A
		// recorded commit's remote is shown to everyone who checks it.
		src.Remote = bundle.PublicRemote(src.Remote)
	}
	m = bundle.Canonical(m)
	b := model.Bundle{Digest: bundle.Digest(m), Manifest: m, Source: src, UploadedBy: c.Principal, CreatedAt: s.opts.Now().UTC()}
	_, err := iface.PutJSON(r.Context(), s.host.Records, iface.KindBundle, bundleKey(c.Principal, b.Digest), b, iface.Precondition{MustNotExist: true})
	if errors.Is(err, iface.ErrConflict) {
		// The same files announced again: the latest announcement's source
		// describes them (drift.go needs a clean commit's).
		err = s.updateBundleSource(r.Context(), c.Principal, b)
	}
	if err != nil {
		s.problem(w, r, err)
		return
	}
	missing, err := s.missingContent(r.Context(), c.Principal, m)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	s.auditBundle(r.Context(), c, b, model.AuditBundleAnnounce)
	writeJSON(w, http.StatusOK, struct {
		BundleDigest string   `json:"bundle_digest"`
		Missing      []string `json:"missing"`
	}{b.Digest, missing})
}

// missingContent returns the distinct content digests of m that principal can't
// use, sorted: those it has not uploaded itself, and those it uploaded whose
// stored copy is gone (expired by retention). Content other callers uploaded counts
// as missing, so the answer reveals nothing about anyone else's uploads.
func (s *Server) missingContent(ctx context.Context, principal string, m []model.ManifestEntry) ([]string, error) {
	var digests []string
	seen := map[string]bool{}
	for _, e := range m {
		if !seen[e.Digest] {
			seen[e.Digest] = true
			digests = append(digests, e.Digest)
		}
	}
	missing := make([]bool, len(digests))
	errs := make([]error, len(digests))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, d := range digests {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			ok, err := s.possesses(ctx, principal, d)
			if err == nil && ok {
				ok, err = s.host.Blobs.Exists(ctx, model.ContentKey(d))
			}
			missing[i], errs[i] = !ok, err
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := []string{}
	for i, d := range digests {
		if missing[i] {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out, nil
}

// possesses reports whether principal has uploaded the content with this digest.
func (s *Server) possesses(ctx context.Context, principal, digest string) (bool, error) {
	_, err := s.host.Records.Get(ctx, iface.KindDedupe, possessionKey(principal, digest))
	if errors.Is(err, iface.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// loadBundle returns the caller's bundle record.
func (s *Server) loadBundle(ctx context.Context, principal, digest string) (model.Bundle, error) {
	var b model.Bundle
	if !bundle.ValidDigest(digest) {
		return b, notFound("Bundle " + fmt.Sprintf("%.80q", digest))
	}
	_, err := iface.GetJSON(ctx, s.host.Records, iface.KindBundle, bundleKey(principal, digest), &b)
	if errors.Is(err, iface.ErrNotFound) {
		return b, notFound("Bundle " + digest + " (announce it with POST /v1/bundles first)")
	}
	return b, err
}

// PutV1BundlesDigestContent stores uploaded content after validating every file
// against the caller's announced manifest and the bundle rules.
func (s *Server) PutV1BundlesDigestContent(w http.ResponseWriter, r *http.Request, digest string, _ gen.PutV1BundlesDigestContentParams) {
	c := callerFrom(r)
	if !s.requireAssignment(w, r, c) {
		return
	}
	b, err := s.loadBundle(r.Context(), c.Principal, digest)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	byPath := make(map[string]model.ManifestEntry, len(b.Manifest))
	for _, e := range b.Manifest {
		byPath[e.Path] = e
	}
	err = bundle.ReadTar(r.Body, s.limits, func(f bundle.File) error {
		e, ok := byPath[f.Path]
		if !ok {
			return &bundle.Error{Path: f.Path, Rule: "manifest", Reason: "file is not in the announced manifest"}
		}
		if int64(len(f.Data)) != e.Size || bundle.ContentDigest(f.Data) != e.Digest {
			return &bundle.Error{Path: f.Path, Rule: "manifest", Reason: "content does not match the manifest's size and digest"}
		}
		// Stored once for everyone; the copy already there has the same digest.
		err := s.host.Blobs.Put(r.Context(), model.ContentKey(e.Digest), bytes.NewReader(f.Data), true)
		if err != nil && !errors.Is(err, iface.ErrExists) {
			return err
		}
		// The caller has now shown it holds this content, whoever stored it first.
		_, err = iface.PutJSON(r.Context(), s.host.Records, iface.KindDedupe, possessionKey(c.Principal, e.Digest),
			possession{Digest: e.Digest, Size: e.Size, CreatedAt: s.opts.Now().UTC()}, iface.Precondition{})
		return err
	})
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.problem(w, r, tooLarge(mbe.Limit))
			return
		}
		if bodyStalled(r) {
			// The tar reader reports a cut-off body as a malformed stream.
			s.problem(w, r, stalledBody())
			return
		}
		var be *bundle.Error
		if !errors.As(err, &be) {
			// A failed read of the body is the caller's stream, not our fault.
			if errors.Is(err, io.ErrUnexpectedEOF) {
				s.problem(w, r, invalid("The upload ended early."))
				return
			}
		}
		s.problem(w, r, bundle.Problem(err))
		return
	}
	s.auditBundle(r.Context(), c, b, model.AuditBundleUpload)
	w.WriteHeader(http.StatusNoContent)
}

// auditBundle records an accepted bundle announcement or upload: both change what
// the platform stores. Refusals are audited by the middleware.
func (s *Server) auditBundle(ctx context.Context, c authz.Caller, b model.Bundle, action model.AuditAction) {
	s.audit(ctx, model.AuditRecord{
		Action: action, Principal: c.Principal, CallerType: c.CallerType(""), Issuer: c.Issuer,
		BundleDigest: b.Digest, Source: b.Source, Decision: decisionAllowed,
	})
}

// bundleFiles reads every file of principal's bundle from the content store. Every
// file must be content principal uploaded itself; anything else, including content
// that is stored only because another caller uploaded it, is a not_ready problem
// naming how much is missing.
func (s *Server) bundleFiles(ctx context.Context, principal string, b model.Bundle) ([]bundle.File, error) {
	if err := s.bundleComplete(ctx, principal, b); err != nil {
		return nil, err
	}
	return s.readBundleFiles(ctx, b)
}

// bundleComplete checks, without reading any content, that every file of
// principal's bundle is content principal uploaded itself and is still stored.
// Anything else is a not_ready problem naming how much is missing.
func (s *Server) bundleComplete(ctx context.Context, principal string, b model.Bundle) error {
	missing, err := s.missingContent(ctx, principal, b.Manifest)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return apierr.New(apierr.CheckNotReady, "Bundle incomplete",
			fmt.Sprintf("%d files of bundle %s are not uploaded. Upload them with PUT /v1/bundles/%s/content.", len(missing), b.Digest, b.Digest))
	}
	return nil
}

// readBundleFiles reads every file of a bundle that bundleComplete accepted
// into memory. Content removed since is iface.ErrNotFound.
func (s *Server) readBundleFiles(ctx context.Context, b model.Bundle) ([]bundle.File, error) {
	files := make([]bundle.File, 0, len(b.Manifest))
	for _, e := range b.Manifest {
		rc, err := s.host.Blobs.Get(ctx, model.ContentKey(e.Digest))
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, e.Size+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		// Content is checked again on the way out: the store is trusted for
		// availability, not integrity.
		if bundle.ContentDigest(data) != e.Digest {
			return nil, fmt.Errorf("content %s does not match its digest", e.Digest)
		}
		files = append(files, bundle.File{Path: e.Path, Data: data})
	}
	return files, nil
}

// GetV1Units lists the units in one of the caller's stored bundles.
func (s *Server) GetV1Units(w http.ResponseWriter, r *http.Request, params gen.GetV1UnitsParams) {
	c := callerFrom(r)
	if !s.requireAssignment(w, r, c) {
		return
	}
	var units []string
	var err error
	switch digest := deref(params.BundleDigest); {
	case digest != "" && (params.Revision != nil || params.Workspace != nil):
		err = invalid("Send bundle_digest, or workspace and revision (a recorded default-branch commit), not both.")
	case digest != "":
		units, err = s.listUnits(r.Context(), c, digest)
	case params.Revision == nil && params.Workspace == nil:
		err = invalid("Send bundle_digest, or workspace and revision (a recorded default-branch commit).")
	default:
		units, err = s.recordedUnits(r.Context(), c, deref(params.Workspace), deref(params.Revision))
	}
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Units []string `json:"units"`
	}{units})
}

// listUnits lists the units in one of the caller's stored bundles, sorted. It
// is shared by GET /v1/units and the remote list_units tool; the caller must
// already have passed requireAssignment.
func (s *Server) listUnits(ctx context.Context, c authz.Caller, digest string) ([]string, error) {
	b, err := s.loadBundle(ctx, c.Principal, digest)
	if err != nil {
		return nil, err
	}
	files, err := s.bundleFiles(ctx, c.Principal, b)
	if err != nil {
		return nil, err
	}
	return s.unitsOf(files)
}

// unitsOf lists the units in a bundle's files, sorted.
func (s *Server) unitsOf(files []bundle.File) ([]string, error) {
	dir, err := os.MkdirTemp("", "specplan-units-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := writeFiles(dir, files); err != nil {
		return nil, err
	}
	units, err := s.opts.FindUnits(dir, ".", true)
	if err != nil {
		return nil, apierr.New(apierr.CheckBundleValidation, "Units could not be listed", "The bundle's layout was not understood.")
	}
	out := []string{}
	for _, u := range units {
		out = append(out, u.Dir)
	}
	slices.Sort(out)
	return out, nil
}

// writeFiles writes validated bundle files under dir without following links.
func writeFiles(dir string, files []bundle.File) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		native := filepath.FromSlash(f.Path)
		if d := filepath.Dir(native); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		if err := root.WriteFile(native, f.Data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
