package devcontainer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/ahjodevtools"
	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/ahjoruntime"
	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
)

// Image aliases used by the build pipeline. ahjo-osbase is the local copy
// of upstream `images:ubuntu/24.04` (pulled once per ahjo version bump);
// ahjo-base is the published result of applying the curated upstream
// Features plus ahjo's two embedded Features on top.
const (
	UpstreamRemote = "images:ubuntu/24.04"
	OSBaseAlias    = "ahjo-osbase"
	AhjoBaseAlias  = "ahjo-base"

	// remoteUser is the canonical Ubuntu cloud-image user. The Feature
	// runner passes this through as `_REMOTE_USER`; each install.sh reads
	// it rather than hardcoding `ubuntu` so future renames touch only
	// this constant + the runtime callers (raw.idmap stays at UID 1000).
	remoteUser     = "ubuntu"
	remoteUserHome = "/home/ubuntu"
)

// upstreamBaseFeatures is the curated set of devcontainer Features baked
// into ahjo-base. Order in the resolved apply chain is driven by each
// Feature's own `dependsOn` / `installsAfter` metadata — listing them
// here just declares the install set. Versions are pinned to the major
// only (`:1`, `:2`) so ahjo's rolling-current-toolchains convention
// keeps applying: each `ahjo update` rebuilds ahjo-base with whatever's
// current under that major.
var upstreamBaseFeatures = []string{
	"ghcr.io/devcontainers/features/common-utils:2",
	"ghcr.io/devcontainers/features/git:1",
	"ghcr.io/devcontainers/features/github-cli:1",
}

// embeddedFeature couples a Feature ID with the Materialize fn that
// extracts its embedded files into a tmp dir. The build pipeline applies
// these in the order they appear in embeddedBaseFeatures, after the
// upstream Features above and before `incus publish`.
type embeddedFeature struct {
	id          string
	materialize func(dst string) error
	options     map[string]string // passed to install.sh as env vars
}

// embeddedBaseFeatures is the fixed apply order for ahjo's own embedded
// Features. ahjo-runtime first because it wires the runtime contract
// ahjo's Go code depends on (sshd-as-a-service, ahjo-mirror, claude,
// ahjo-claude-prepare). ahjo-default-dev-tools after because rtk's
// `rtk init -g --auto-patch` patches the ~/.claude/ tree laid down by
// ahjo-runtime's claude installer.
var embeddedBaseFeatures = []embeddedFeature{
	{id: ahjoruntime.FeatureID, materialize: ahjoruntime.Materialize},
	{id: ahjodevtools.FeatureID, materialize: ahjodevtools.Materialize},
}

// BuildAhjoBase pulls upstream Ubuntu (idempotently), launches a transient
// container, applies the curated upstream Features (resolved by their own
// dep metadata) followed by ahjo's embedded Features and the harnesses enabled
// in config.toml, publishes the result as `ahjo-base`, and deletes the
// transient container.
//
// Force-rebuilds when force is true: deletes the ahjo-base alias before
// publishing so a stale image doesn't shadow the new one. The osbase
// alias stays — it's just a local mirror of upstream and re-pulling it
// every update would slow `ahjo update` for no gain.
func BuildAhjoBase(ctx context.Context, out io.Writer, force bool) error {
	if force {
		if err := incus.DeleteImageAlias(AhjoBaseAlias); err != nil {
			return fmt.Errorf("clear %s alias: %w", AhjoBaseAlias, err)
		}
		fmt.Fprintln(out, "  → cleared ahjo-base alias for force-rebuild")
	}

	fmt.Fprintf(out, "  → ensuring %s is in local image store as alias %s\n", UpstreamRemote, OSBaseAlias)
	if err := incus.ImageCopyRemote(ctx, UpstreamRemote, OSBaseAlias); err != nil {
		return err
	}

	suffix, err := randSuffix()
	if err != nil {
		return fmt.Errorf("mint build container name: %w", err)
	}
	buildName := "ahjo-build-" + suffix

	// Always tear down the transient container — both on success (cleanup)
	// and on failure (don't leak orphaned containers). ContainerDeleteForce
	// already tolerates "not found".
	defer func() {
		if err := incus.ContainerDeleteForce(buildName); err != nil {
			fmt.Fprintf(out, "  warn: cleanup %s: %v\n", buildName, err)
		}
	}()

	fmt.Fprintf(out, "  → incus launch %s %s\n", OSBaseAlias, buildName)
	if err := incus.Launch(ctx, OSBaseAlias, buildName); err != nil {
		return err
	}

	fmt.Fprintln(out, "  → waiting for systemd to come up")
	if err := incus.WaitReady(ctx, buildName, 60*time.Second); err != nil {
		return err
	}

	// Harden apt before any Feature's install.sh runs apt-get. Bakes into
	// ahjo-base, so every repo/branch container inherits it for Feature +
	// warm installs.
	if err := writeAptResilience(ctx, buildName, out); err != nil {
		return err
	}

	env := RuntimeEnv()

	if err := applyUpstreamBaseFeatures(ctx, buildName, env, out); err != nil {
		return err
	}

	for _, ef := range embeddedBaseFeatures {
		if err := applyEmbedded(ctx, buildName, ef, env, out); err != nil {
			return err
		}
	}

	if err := bakeHarnesses(ctx, buildName, out); err != nil {
		return err
	}

	fmt.Fprintf(out, "  → incus stop %s\n", buildName)
	if err := incus.Stop(buildName); err != nil {
		return err
	}

	fmt.Fprintf(out, "  → incus publish %s --alias %s\n", buildName, AhjoBaseAlias)
	return incus.Publish(ctx, buildName, AhjoBaseAlias)
}

// aptResilienceConf hardens apt against transient ports.ubuntu.com flakes —
// chiefly the brief window during a mirror publish where the package index
// already lists a version whose .deb still 404s in the pool, plus slow-mirror
// stalls. Retries let apt re-resolve the round-robin mirror and pick up a
// synced backend (with apt 2.x's automatic backoff between attempts) instead
// of failing the whole Feature install on the first miss; the timeouts cap a
// hung connection so a retry actually gets a turn. The 80- prefix loads it
// after apt's own defaults so these win.
const aptResilienceConf = `Acquire::Retries "3";
Acquire::http::Timeout "30";
Acquire::https::Timeout "30";
`

// writeAptResilience drops aptResilienceConf into the build container's
// apt.conf.d as root, before the upstream Features whose install.sh calls
// apt-get update/upgrade. apt.conf.d already exists on the Ubuntu base; the
// mkdir -p is belt-and-suspenders.
func writeAptResilience(ctx context.Context, buildName string, out io.Writer) error {
	fmt.Fprintln(out, "  → writing apt retry/timeout config (/etc/apt/apt.conf.d/80-ahjo-retries)")
	script := "set -e\n" +
		"mkdir -p /etc/apt/apt.conf.d\n" +
		"cat > /etc/apt/apt.conf.d/80-ahjo-retries <<'EOF'\n" +
		aptResilienceConf +
		"EOF\n"
	if _, err := incus.ExecContext(ctx, buildName, "sh", "-c", script); err != nil {
		return fmt.Errorf("write apt resilience config: %w", err)
	}
	return nil
}

// applyUpstreamBaseFeatures fetches, resolves, and applies the curated
// upstream Feature set in the order their dep metadata dictates. Mirrors
// the cli/features.go fetch closure used at repo-add time, with two
// differences: there's no trust prompt (every source is auto-trusted
// under CuratedTrustedGlob), and there are no per-Feature options to
// thread through (we pass them as empty maps).
func applyUpstreamBaseFeatures(ctx context.Context, container string, env map[string]string, out io.Writer) error {
	tmpRoot, err := os.MkdirTemp("", "ahjo-base-upstream-")
	if err != nil {
		return fmt.Errorf("mktemp for upstream features: %w", err)
	}
	defer os.RemoveAll(tmpRoot)

	fetcher := &Fetcher{}
	fetch := func(ctx context.Context, ref FeatureRef, opts map[string]any) (FetchedFeature, error) {
		dir := filepath.Join(tmpRoot, SafeRefDir(ref.String()))
		if err := fetcher.Fetch(ctx, ref, dir); err != nil {
			return FetchedFeature{}, err
		}
		meta, err := ReadMetadata(dir, ref.String())
		if err != nil {
			return FetchedFeature{}, err
		}
		// Same default-materialization step as the user-Feature path
		// (cli/features.go). Required for the curated base set —
		// `git:1`'s `version` default is `os-provided`; passing nothing
		// leaves install.sh's `GIT_VERSION=${VERSION}` empty and the
		// script aborts with "Invalid git version:".
		mergedOpts := ApplyOptionDefaults(opts, meta)
		stringOpts, err := NormalizeOptions(mergedOpts)
		if err != nil {
			return FetchedFeature{}, fmt.Errorf("feature %s: %w", ref, err)
		}
		return FetchedFeature{
			Ref: ref,
			Feature: Feature{
				ID:      ref.String(),
				Dir:     dir,
				Options: stringOpts,
			},
			Metadata: meta,
		}, nil
	}

	topLevel := make(map[string]any, len(upstreamBaseFeatures))
	for _, src := range upstreamBaseFeatures {
		topLevel[src] = map[string]any{}
	}

	ordered, err := Resolve(ctx, topLevel, fetch)
	if err != nil {
		return fmt.Errorf("resolve upstream base features: %w", err)
	}

	for _, ff := range ordered {
		fmt.Fprintf(out, "  → applying upstream feature %s\n", ff.Ref)
		if err := Apply(ctx, container, ff.Feature, env, out); err != nil {
			return fmt.Errorf("feature %s: %w", ff.Ref, err)
		}
	}
	return nil
}

// applyEmbedded materializes and applies one of ahjo's embedded Features.
// The tmp dir is per-Feature (rather than one shared root) so a failure
// in materialize / Apply leaves a self-contained tree that's safe to
// `os.RemoveAll` regardless of which Feature blew up.
func applyEmbedded(ctx context.Context, container string, ef embeddedFeature, env map[string]string, out io.Writer) error {
	tmpDir, err := os.MkdirTemp("", "ahjo-base-embedded-"+ef.id+"-")
	if err != nil {
		return fmt.Errorf("mktemp for %s: %w", ef.id, err)
	}
	defer os.RemoveAll(tmpDir)
	if err := ef.materialize(tmpDir); err != nil {
		return fmt.Errorf("materialize %s: %w", ef.id, err)
	}
	fmt.Fprintf(out, "  → applying embedded feature %s\n", ef.id)
	return Apply(ctx, container, Feature{ID: ef.id, Dir: tmpDir, Options: ef.options}, env, out)
}

// bakeHarnesses installs the enabled optional harnesses into the build
// container. A failed install only warns: a force rebuild has already dropped
// the old ahjo-base, so aborting would leave no image at all because one
// vendor's download was down. Repos added from the resulting image install the
// missing harness on first attach. Only cancellation is returned.
func bakeHarnesses(ctx context.Context, container string, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(out, "  warn: %v; building %s with Claude Code only\n", err, AhjoBaseAlias)
		return nil
	}
	enabled, unknown := harness.Resolve(cfg.Harnesses)
	for _, name := range unknown {
		fmt.Fprintf(out, "  warn: config.toml: ignoring unknown harness %q\n", name)
	}
	for _, h := range enabled {
		if h.ID == harness.Claude {
			continue // ahjo-runtime installed it
		}
		// One at a time, so one failure doesn't cost the others.
		if err := ApplyHarness(ctx, container, h.ID, out); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(out, "  warn: could not install %s into %s: %v\n        repos added from this image will install it on first attach; `ahjo update` tries again\n", h.Name, AhjoBaseAlias, err)
		}
	}
	return nil
}

// ApplyHarness installs one optional harness into a running container. Shared
// by the image build and the attach path, so both produce the same layout.
// Safe to repeat.
func ApplyHarness(ctx context.Context, container string, id harness.ID, out io.Writer) error {
	return applyEmbedded(ctx, container, embeddedFeature{
		id:          ahjoharnesses.FeatureID,
		materialize: ahjoharnesses.Materialize,
		options:     map[string]string{ahjoharnesses.OptionHarnesses: string(id)},
	}, RuntimeEnv(), out)
}

// RuntimeEnv is the user-identity envelope every Feature gets. Kept in
// one place so a future user rename (Phase 4) is a single edit to
// remoteUser / remoteUserHome, not a per-Feature audit. Exported so
// the Phase 2b repo-add path can reuse the same envelope when applying
// user-supplied Features.
func RuntimeEnv() map[string]string {
	return map[string]string{
		"_REMOTE_USER":         remoteUser,
		"_REMOTE_USER_HOME":    remoteUserHome,
		"_CONTAINER_USER":      remoteUser,
		"_CONTAINER_USER_HOME": remoteUserHome,
	}
}

func randSuffix() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
