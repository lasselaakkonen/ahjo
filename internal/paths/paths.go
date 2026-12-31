// Package paths centralizes the on-disk layout of ahjo's state directories.
package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	AhjoDirName      = ".ahjo"
	SharedDirName    = ".ahjo-shared"
	RegistryFile     = "registry.toml"
	PortsFile        = "ports.json"
	ConfigFile       = "config.toml"
	TopSelectionFile = "top-selection.json"
	LockFile         = ".lock"
	SSHConfigFile    = "ssh-config"
	AliasesFile      = "aliases"
	RepoAliasesFile  = "repo-aliases"
	KnownHostsFile   = "known_hosts"
	AhjoBaseProfile  = "ahjo-base"

	// RepoMountPath is where each branch container holds its checkout.
	// Containers no longer bind-mount a host worktree — `git clone` runs
	// inside the container at this path during `ahjo repo add`, and
	// `incus copy` reflinks /repo into branch containers.
	RepoMountPath = "/repo"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		panic(fmt.Errorf("user home not resolvable: %w", err))
	}
	return h
}

// Expand resolves a leading ~ to the user's home directory.
func Expand(p string) string {
	if p == "" {
		return p
	}
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

func AhjoDir() string { return filepath.Join(home(), AhjoDirName) }

// SharedDir is the directory both Mac-side and in-VM ahjo read/write so that
// ssh-config, aliases, and known_hosts are visible from both sides. On Mac
// and in the Lima VM it resolves to <mac-home>/.ahjo-shared (same physical
// path via virtiofs); on standalone Linux it falls back to ~/.ahjo-shared.
func SharedDir() string {
	if mac, ok := MacHostHome(); ok {
		return filepath.Join(mac, SharedDirName)
	}
	return filepath.Join(home(), SharedDirName)
}
func RegistryPath() string { return filepath.Join(AhjoDir(), RegistryFile) }
func PortsPath() string    { return filepath.Join(AhjoDir(), PortsFile) }
func ConfigPath() string   { return filepath.Join(AhjoDir(), ConfigFile) }

// TopSelectionPath is the `ahjo top` UI's remembered selection (focused panel
// + highlighted repo/branch), so reopening the TUI lands where the user left.
// VM-local, like the rest of AhjoDir: the selection belongs to wherever the
// TUI process runs (Mac shim or in-VM), not the shared cross-host state.
func TopSelectionPath() string { return filepath.Join(AhjoDir(), TopSelectionFile) }
func LockPath() string         { return filepath.Join(AhjoDir(), LockFile) }

// LastHarnessPath records the harness launched most recently, by any route.
func LastHarnessPath() string { return filepath.Join(AhjoDir(), "last-harness") }

// CodexRenewLockPath serializes Codex login renewal. Separate from LockPath so
// a slow network call can't block unrelated ahjo commands.
func CodexRenewLockPath() string { return filepath.Join(AhjoDir(), "codex-renew.lock") }

func SSHConfigPath() string { return filepath.Join(SharedDir(), SSHConfigFile) }
func AliasesPath() string   { return filepath.Join(SharedDir(), AliasesFile) }

// RepoAliasesPath is the alias→repo-slug mapping. Written by the in-VM ahjo,
// read by the Mac shim to resolve which Keychain account to read/write for a
// given user-typed alias. Both repo aliases (e.g. "acme/api") and branch
// aliases (e.g. "acme/api@main") resolve to the parent repo's slug.
func RepoAliasesPath() string { return filepath.Join(SharedDir(), RepoAliasesFile) }
func KnownHostsPath() string  { return filepath.Join(SharedDir(), KnownHostsFile) }
func HostKeysDir() string     { return filepath.Join(AhjoDir(), "host-keys") }

// RefreshBaseLogPath is where the detached `_refresh-base` subprocess (spawned
// by `ahjo rm` to pre-pull a repo's base container) writes its stdout/stderr.
// Append-only across runs; users tail this when a follow-up `ahjo create`
// shows commits older than expected.
func RefreshBaseLogPath() string { return filepath.Join(AhjoDir(), "refresh-base.log") }

func SlugHostKeysDir(slug string) string { return filepath.Join(HostKeysDir(), slug) }

// SlugAncestorPubkeysDir holds one .pub file per pubkey trusted by this
// layer, staged for read-only bind-mount into the new container at
// /etc/ssh/ahjo-ancestor-pubkeys/. The child's ahjo reads from that path
// as a third source for its own authorized_keys, so the pubkey set
// propagates across arbitrarily-nested ahjo layers without depending on a
// Mac-specific virtiofs window. See the comments in
// internal/ssh/authkeys.go for the recursion details.
func SlugAncestorPubkeysDir(slug string) string {
	return filepath.Join(SlugHostKeysDir(slug), "ancestor-pubkeys")
}

// AncestorPubkeysMount is the fixed in-container path where each ahjo
// layer mounts the parent's pubkey relay. Same on every layer, so the
// child's pubKeyHomes() lookup is identical regardless of depth.
//
// Declared as a var (not const) only to give tests a seam: in production
// it's set once at process start and never written. Tests in the ssh
// package override it to a tempdir so the host's real relay (present
// when those tests run inside an ahjo-nested layer) doesn't leak into
// fixtures that expect a clean slate.
var AncestorPubkeysMount = "/etc/ssh/ahjo-ancestor-pubkeys"

// RepoEnvDir holds per-repo .env files (one per slug, mode 0600). Each file
// is layered over ~/.ahjo/.env by branchEnv so PATs scoped to one repo never
// leak into containers for another repo.
//
// The dir lives under SharedDir() — i.e. on the user's actual host filesystem
// (Mac home via virtiofs on macOS, the user's home on standalone Linux) —
// rather than inside the Lima VM disk image. This keeps per-repo PATs with
// the user across `limactl delete` / VM re-creation and matches the principle
// that user-owned state belongs on the host the user is sitting at.
func RepoEnvDir() string { return filepath.Join(SharedDir(), "repo-env") }

// SlugEnvPath is the per-repo .env file for slug.
func SlugEnvPath(slug string) string { return filepath.Join(RepoEnvDir(), slug+".env") }

// KeychainCleanupDir is the marker-file drop point the in-VM ahjo writes when
// a repo's per-repo PAT should be deleted from the Mac Keychain. The Mac shim
// reads this directory after every relay and runs `security
// delete-generic-password` for each marker. Lives under SharedDir() so the
// shim and the in-VM build see the same paths via virtiofs.
func KeychainCleanupDir() string { return filepath.Join(SharedDir(), ".keychain-cleanup") }

// KeychainCleanupMarker is the marker file path for slug.
func KeychainCleanupMarker(slug string) string {
	return filepath.Join(KeychainCleanupDir(), slug)
}

// MirrorSnapshotsDir holds per-slug revert metadata for `ahjo mirror`. It lives
// under AhjoDir() (VM-local), not SharedDir(): only the in-VM ahjo reads it, so
// there is no cross-visibility requirement with the Mac shim. For git-work-tree
// targets the actual snapshot lives as refs in the target's own (never-mirrored)
// .git; this dir only holds the tiny ".empty" marker for fresh-empty targets.
func MirrorSnapshotsDir() string { return filepath.Join(AhjoDir(), "mirror-snapshots") }

// MirrorSnapshotDir is the per-slug subdirectory under MirrorSnapshotsDir.
func MirrorSnapshotDir(slug string) string { return filepath.Join(MirrorSnapshotsDir(), slug) }

// MirrorRunDir holds the host-side mirror daemon's runtime files: the state
// file (source of truth for "a mirror is configured"), the daemon lock (held
// = daemon alive), its status file and its log. VM-local like the snapshots.
func MirrorRunDir() string { return filepath.Join(AhjoDir(), "mirror") }

// MirrorStatePath is written by the CLI under the ahjo lockfile.
func MirrorStatePath() string { return filepath.Join(MirrorRunDir(), "state.json") }

// MirrorDaemonLockPath is flock-ed by the daemon for its whole lifetime.
func MirrorDaemonLockPath() string { return filepath.Join(MirrorRunDir(), "daemon.lock") }

// MirrorStatusPath is written by the daemon (phase, version).
func MirrorStatusPath() string { return filepath.Join(MirrorRunDir(), "status.json") }

// MirrorLogPath is the daemon's log, tailed by `ahjo mirror logs`.
func MirrorLogPath() string { return filepath.Join(MirrorRunDir(), "daemon.log") }

// MirrorLegacySweptPath marks that the one-time removal of pre-host-writer
// mirrors (a writable /mirror disk device + in-container unit) has run.
func MirrorLegacySweptPath() string { return filepath.Join(MirrorRunDir(), "legacy-swept") }

// EnsureSkeleton creates the ~/.ahjo/ directory tree (idempotent).
func EnsureSkeleton() error {
	for _, d := range []string{
		AhjoDir(), HostKeysDir(), RepoEnvDir(), MirrorSnapshotsDir(), MirrorRunDir(),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	return ensureShared()
}

func ensureShared() error {
	if err := os.MkdirAll(SharedDir(), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", SharedDir(), err)
	}
	return nil
}
