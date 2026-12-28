// Package app coordinates the domain packages into use cases and owns the
// transaction boundaries. It does not redefine domain rules: eligibility,
// authority, status, and verdicts come from task, dependency, execution,
// and verification.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zachbornheimer/ai-task/internal/proof"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

// Config configures an Engine.
type Config struct {
	// Path of the SQLite database. Empty selects DefaultPath(); ":memory:"
	// opens a private in-memory store.
	Path string
	// Now supplies the clock; nil means time.Now. Tests inject a fake clock
	// to expire leases deterministically.
	Now func() time.Time
	// NewTaskID supplies task IDs; nil means random. Tests inject a
	// deterministic generator for golden output.
	NewTaskID func() task.ID
	// WorkspaceRoot holds per-attempt worktrees for projects that do not
	// set their own; empty means DefaultWorkspaceRoot().
	WorkspaceRoot string
	// LogRoot holds verification run logs; empty means DefaultLogRoot().
	LogRoot string
	// PollInterval bounds how long a waiting Claim sleeps between checks
	// when no in-process notification arrives (other processes may have
	// changed the store). Zero means 2s.
	PollInterval time.Duration
	// HeartbeatInterval is how often a long operation renews its lease.
	// Zero means execution.HeartbeatInterval.
	HeartbeatInterval time.Duration
	// Lease is the lease every claim grants. Zero means
	// execution.DefaultLease (30 minutes); only tests need another value.
	Lease time.Duration
	// Switch creates task worktrees. Nil means WorktrunkSwitcher.
	Switch workspace.Switcher
	// Actor is recorded on newly created tasks (ATASK_ACTOR or USER).
	Actor string
	// Cwd is the working directory of the process that opened the engine,
	// stamped onto newly created tasks.
	Cwd string
	// Runtime authorizes discovery of rootless claims owned by this runtime.
	Runtime *workspace.RuntimeIdentity
	// ProofBudget, when > 0, replaces every run's contract budget (tests).
	ProofBudget time.Duration
	// Sandbox confines checks and actions. Nil reads [sandbox] from the
	// user's config.toml (strict when absent).
	Sandbox *proof.SandboxConfig
	// StoreDriver names the database/sql driver a SQLite store opens with;
	// empty means sqlite.DefaultDriver. Tests wrap the driver to count the
	// statements a command issues.
	StoreDriver string
}

// Engine is the single entry point for every use case. One Engine per
// process is the norm; it is safe for concurrent use.
type Engine struct {
	store   *sqlite.Store
	now     func() time.Time
	newID   func() task.ID
	wsRoot  string
	logRoot string
	poll    time.Duration
	// heartbeatEvery is the lease renewal interval of long operations.
	heartbeatEvery time.Duration
	lease          time.Duration
	swt            workspace.Switcher
	actor          string
	cwd            string
	runtime        *workspace.RuntimeIdentity
	proofBudget    time.Duration
	sandbox        proof.SandboxConfig

	mu      sync.Mutex
	changed chan struct{}

	// faults is the crash-injection seam used by tests (see fault()).
	faults func(point string) error
}

// Open opens the store and applies migrations.
func Open(ctx context.Context, cfg Config) (*Engine, error) {
	var owner *workspace.RuntimeIdentity
	if cfg.Runtime != nil {
		if !cfg.Runtime.Valid() {
			return nil, errors.New("invalid runtime identity")
		}
		identity := *cfg.Runtime
		owner = &identity
	}
	path := cfg.Path
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return nil, err
		}
	}
	sandbox, err := sandboxConfigOf(cfg)
	if err != nil {
		return nil, err
	}
	driverName := cfg.StoreDriver
	if driverName == "" {
		driverName = sqlite.DefaultDriver
	}
	st, err := sqlite.OpenWithDriver(ctx, path, driverName)
	if err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newID := cfg.NewTaskID
	if newID == nil {
		newID = task.NewID
	}
	wsRoot := cfg.WorkspaceRoot
	if wsRoot == "" {
		wsRoot = DefaultWorkspaceRoot(path)
	}
	logRoot := cfg.LogRoot
	if logRoot == "" {
		logRoot = DefaultLogRoot(path)
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	hb := cfg.HeartbeatInterval
	if hb <= 0 {
		hb = execution.HeartbeatInterval
	}
	lease := cfg.Lease
	if lease <= 0 {
		lease = execution.DefaultLease
	}
	// Storage keeps millisecond precision; truncating here keeps values the
	// caller sees identical to what a later read returns.
	return &Engine{
		store: st, now: func() time.Time { return now().UTC().Truncate(time.Millisecond) },
		newID: newID, wsRoot: wsRoot, logRoot: logRoot, poll: poll, heartbeatEvery: hb, lease: lease, changed: make(chan struct{}),
		swt: cfg.Switch, actor: cfg.Actor, cwd: cfg.Cwd, proofBudget: cfg.ProofBudget, sandbox: sandbox,
		runtime: owner,
	}, nil
}

// Close releases the store.
func (e *Engine) Close() error { return e.store.Close() }

// Path returns the database path in use.
func (e *Engine) Path() string { return e.store.Path() }

// notify wakes in-process waiters after a mutation.
func (e *Engine) notify() {
	e.mu.Lock()
	close(e.changed)
	e.changed = make(chan struct{})
	e.mu.Unlock()
}

// changes returns a channel closed on the next in-process mutation.
func (e *Engine) changes() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.changed
}

// DefaultPath returns the database the engine opens when no path is given:
// ATASK_DB_URL first (a postgres:// URL or a sqlite:// path), then the local
// SQLite path. Task state lives outside any source repository.
func DefaultPath() (string, error) {
	if p := os.Getenv("ATASK_DB_URL"); p != "" {
		return p, nil
	}
	return DefaultLocalPath()
}

// DefaultLocalPath returns the local SQLite state path: ATASK_DB, else the
// OS-appropriate default. ATASK_DB_URL never applies here: a local file is
// what sync reads and what an unset ATASK_DB_URL opens.
func DefaultLocalPath() (string, error) {
	if p := os.Getenv("ATASK_DB"); p != "" {
		return p, nil
	}
	base, err := stateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "atask", "atask.db"), nil
}

// localStateRoot names the directory that holds the engine's local state
// (workspaces, logs, sessions, hook state) when the database itself is
// remote and has no directory to sit beside.
func localStateRoot() string {
	base, err := stateDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "atask")
	}
	return filepath.Join(base, "atask")
}

// DefaultWorkspaceRoot places snapshots and quarantined trees beside the
// database, or in the local state directory when the database is remote.
func DefaultWorkspaceRoot(dbPath string) string {
	if sqlite.IsPostgresURL(dbPath) {
		return filepath.Join(localStateRoot(), "workspaces")
	}
	if dbPath == ":memory:" {
		return filepath.Join(os.TempDir(), "atask-workspaces")
	}
	return filepath.Join(filepath.Dir(dbPath), "workspaces")
}

// DefaultLogRoot places verification run logs beside the database, or in
// the local state directory when the database is remote.
func DefaultLogRoot(dbPath string) string {
	if sqlite.IsPostgresURL(dbPath) {
		return filepath.Join(localStateRoot(), "logs")
	}
	if dbPath == ":memory:" {
		return filepath.Join(os.TempDir(), "atask-logs")
	}
	return filepath.Join(filepath.Dir(dbPath), "logs")
}

func stateDir() (string, error) {
	home := func() (string, error) {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", fault.WrapInternal(err, "resolve home directory")
		}
		return h, nil
	}
	if runtime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return base, nil
		}
		h, err := home()
		if err != nil {
			return "", err
		}
		return filepath.Join(h, "AppData", "Local"), nil
	}
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return base, nil
	}
	h, err := home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".local", "state"), nil
}

// --- projects (bootstrap and trusted configuration) ---

// InitResult reports what InitProject did to the directory.
type InitResult struct {
	Project     project.Project `json:"project"`
	CreatedRepo bool            `json:"created_repo"`
	// UntrackedFiles lists what the directory already held when init
	// created the repository. init never commits them; Warning says so.
	UntrackedFiles []string `json:"untracked_files,omitempty"`
	Warning        string   `json:"warning,omitempty"`
	// Existing: the directory was already registered; nothing changed in
	// the database.
	Existing bool `json:"existing,omitempty"`
}

// InitProject registers a Git project. Every project is a Git project: if
// dir is not a repository one is created (with an initial commit); if it is
// inside a repository, the main worktree root is registered. The current
// branch becomes the target branch and integration policy is "promote".
// Nothing is written into the repository's hooks; the CLI's `atask init`
// installs the agent instruction files (see InstallInstructions).
func (e *Engine) InitProject(ctx context.Context, name, dir string) (project.Project, error) {
	res, err := e.InitProjectResult(ctx, name, dir)
	return res.Project, err
}

// refuseHomeOrAncestor rejects a project root that is the user's home
// directory or one of its ancestors, before any repository is created there.
func refuseHomeOrAncestor(dir, root string) error {
	// An unresolvable home must refuse, not register: the guard cannot prove safety.
	home, err := os.UserHomeDir()
	if err != nil {
		return fault.Wrap(err, fault.CodeInvalidInput, "resolve home directory")
	}
	canonicalHome, err := project.CanonicalRoot(home)
	if err != nil {
		return fault.Wrap(err, fault.CodeInvalidInput, "resolve home directory")
	}
	rel, err := filepath.Rel(root, canonicalHome)
	if err != nil {
		return fault.Wrap(err, fault.CodeInvalidInput, "compare project root with home directory")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	shown, err := filepath.Abs(dir)
	if err != nil {
		shown = dir
	}
	return fault.New(fault.CodeInvalidInput, "refusing to register %s: use a project directory or atask project add NAME for work without a repository", shown)
}

// InitProjectResult is InitProject with details about the directory.
func (e *Engine) InitProjectResult(ctx context.Context, name, dir string) (InitResult, error) {
	var res InitResult
	if dir == "" {
		return res, fault.New(fault.CodeInvalidInput, "a project needs a directory")
	}
	now := e.now()
	p := project.Project{ID: project.NewID(), Name: strings.TrimSpace(name), MaxAttempts: project.DefaultMaxAttempts, CreatedAt: now, UpdatedAt: now}
	root, err := project.LocateRoot(dir)
	if err != nil {
		return res, fault.Wrap(err, fault.CodeInvalidInput, "resolve project directory")
	}
	if root == "" {
		if root, err = project.CanonicalRoot(dir); err != nil {
			return res, fault.Wrap(err, fault.CodeInvalidInput, "resolve project directory")
		}
	}
	if err := refuseHomeOrAncestor(dir, root); err != nil {
		return res, err
	}
	if res.CreatedRepo, err = workspace.InitRepo(ctx, root); err != nil {
		return res, err
	}
	if res.CreatedRepo {
		if files, err := workspace.UncommittedFiles(ctx, root); err == nil && len(files) > 0 {
			res.UntrackedFiles = files
			res.Warning = fmt.Sprintf("%d existing file(s) are untracked and not part of the repository's commits; commit them before the baseline can pass (at never commits them itself)", len(files))
		}
	}
	p.RootPath = root
	if p.Name == "" {
		p.Name = filepath.Base(root)
	}
	p.TargetBranch = (workspace.Manager{Repo: root}).DefaultBranch(ctx)
	if err := p.Validate(); err != nil {
		return res, err
	}
	err = e.store.Write(ctx, func(tx *sqlite.Tx) error {
		if p.RootPath != "" {
			if existing, ok, err := tx.GetProjectByRoot(p.RootPath); err != nil {
				return err
			} else if ok {
				// Re-running init is how the instruction files get
				// refreshed; the registration itself is kept as is.
				p, res.Existing = existing, true
				return nil
			}
		}
		return tx.InsertProject(p)
	})
	res.Project = p
	return res, err
}

// Projects lists registered projects.
func (e *Engine) Projects(ctx context.Context) ([]project.Project, error) {
	var out []project.Project
	err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		var err error
		out, err = tx.ListProjects()
		return err
	})
	return out, err
}

// Project loads one project.
func (e *Engine) Project(ctx context.Context, id project.ID) (project.Project, error) {
	var out project.Project
	err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		var err error
		out, err = tx.GetProject(id)
		return err
	})
	return out, err
}

// UpdateProject rewrites a project's trusted configuration (name,
// target branch, attempt budget, retry policy). It
// is never reachable through a session token. Regression check IDs form a
// namespace separate from task checks: a collision with any live task's
// checks is rejected so no task can shadow a project gate.
func (e *Engine) UpdateProject(ctx context.Context, p project.Project) error {
	if err := p.Validate(); err != nil {
		return err
	}
	err := e.store.Write(ctx, func(tx *sqlite.Tx) error {
		return tx.UpdateProject(p, e.now())
	})
	if err == nil {
		e.notify()
	}
	return err
}

// ResolveProject finds the project for a command. Precedence:
//  1. selector: a project ID or unique name (from --project / ATASK_PROJECT).
//     A name matches when project.NameKey is equal ("ai-tooling" is "AI Tooling").
//     An unregistered name registers the repository it names: the one holding
//     dir when its directory name matches, else the only repository of that
//     name beside a registered project root. Any other name is rejected.
//  2. the Git repository containing dir, by registered main-worktree root;
//  3. the longest registered root that contains dir;
//  4. the unregistered repository containing dir, registered under its
//     directory name unless it has no commit or another project already has
//     that name;
//  5. the general project, created on first use. The selector "general"
//     names it directly.
func (e *Engine) ResolveProject(ctx context.Context, selector, dir string) (project.Project, error) {
	var out project.Project
	var register string // repository root to register once the read is over
	err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		if selector == project.GeneralName {
			return errUseGeneral
		}
		if selector != "" {
			if id, err := project.ParseID(selector); err == nil {
				p, err := tx.GetProject(id)
				if fault.Is(err, fault.CodeNotFound) {
					return unknownProject(tx, selector)
				}
				if err != nil {
					return err
				}
				out = p
				return nil
			}
			p, ok, err := tx.GetProjectByName(selector)
			if err != nil {
				return err
			}
			if ok {
				out = p
				return nil
			}
			if register, err = repositoryNamed(tx, selector, dir); err == nil && register == "" {
				return unknownProject(tx, selector)
			}
			return err
		}
		if dir == "" {
			return errUseGeneral
		}
		root, err := project.LocateRoot(dir)
		if err != nil {
			return fault.WrapInternal(err, "locate repository root")
		}
		if root != "" {
			if p, ok, err := tx.GetProjectByRoot(root); err != nil {
				return err
			} else if ok {
				out = p
				return nil
			}
		}
		canon, err := project.CanonicalRoot(dir)
		if err != nil {
			return fault.WrapInternal(err, "canonicalise directory")
		}
		roots, err := tx.ProjectRoots()
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(roots))
		for r := range roots {
			keys = append(keys, r)
		}
		if best := project.MatchRoot(canon, keys); best != "" {
			p, err := tx.GetProject(roots[best])
			out = p
			return err
		}
		if root == "" || !autoRegistrable(root) {
			return errUseGeneral
		}
		// A second project with the same name would make that name
		// ambiguous for --project.
		ps, err := tx.ListProjects()
		if err != nil {
			return err
		}
		key := project.NameKey(filepath.Base(root))
		for i := range ps {
			if key != "" && project.NameKey(ps[i].Name) == key {
				return errUseGeneral
			}
		}
		register = root
		return nil
	})
	if errors.Is(err, errUseGeneral) {
		return e.EnsureGeneral(ctx)
	}
	if err != nil || register == "" {
		return out, err
	}
	// InitProject gives a commitless repository a root commit: only a caller
	// who named the repository asked for that.
	if selector == "" && !workspace.HasCommit(ctx, register) {
		return e.EnsureGeneral(ctx)
	}
	return e.InitProject(ctx, "", register)
}

// autoRegistrable reports whether root may be registered without being asked
// to: a main worktree (.git is a directory, so never a submodule, a stale
// linked worktree or the parent of a bare repository) that is neither the home
// directory nor an ancestor of it, and whose name is not the reserved one.
func autoRegistrable(root string) bool {
	fi, err := os.Lstat(filepath.Join(root, ".git"))
	return err == nil && fi.IsDir() &&
		project.NameKey(filepath.Base(root)) != project.GeneralName &&
		refuseHomeOrAncestor(root, root) == nil
}

// repositoryNamed returns the root of the repository an unregistered project
// name selects, or "" when it selects none. See ResolveProject, rule 1.
func repositoryNamed(tx *sqlite.Tx, name, dir string) (string, error) {
	key := project.NameKey(name)
	if key == "" {
		return "", nil
	}
	if dir != "" {
		// A directory that cannot be resolved (a removed worktree) holds no
		// repository; the registered roots are still searched.
		if root, err := project.LocateRoot(dir); err == nil && project.NameKey(filepath.Base(root)) == key && autoRegistrable(root) {
			return root, nil
		}
	}
	roots, err := tx.ProjectRoots()
	if err != nil {
		return "", err
	}
	var found []string
	searched := map[string]bool{}
	for r := range roots {
		parent := filepath.Dir(r)
		if searched[parent] {
			continue
		}
		searched[parent] = true
		entries, err := os.ReadDir(parent)
		if err != nil {
			continue // the registered root's parent is gone or unreadable
		}
		for _, ent := range entries {
			if !ent.IsDir() || project.NameKey(ent.Name()) != key {
				continue
			}
			if root := filepath.Join(parent, ent.Name()); autoRegistrable(root) {
				found = append(found, root)
			}
		}
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	}
	slices.Sort(found)
	return "", fault.New(fault.CodeInvalidInput, "project name %q matches several unregistered repositories: %s; register one with atask init --path DIR", name, strings.Join(found, ", "))
}

// errUseGeneral is an in-process signal from the read lookup to create
// or load the general project. It is never returned to callers.
// It must not be a fault.Error: Error.Is matches every error of the same
// code, so a CodeNotFound sentinel would swallow "no project with id or
// name" and silently select general.
var errUseGeneral = errors.New("use general")

// unknownProject reports an explicit --project selector that matches no
// registered project. It names the selector and lists the registered
// names so a typo is visible. It must carry CodeInvalidInput, never
// CodeNotFound: only the caller's absence of a selector may fall back to
// general, and that path is signaled by errUseGeneral.
func unknownProject(tx *sqlite.Tx, selector string) error {
	ps, err := tx.ListProjects()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(ps))
	for i := range ps {
		names = append(names, ps[i].Name)
	}
	if len(names) == 0 {
		return fault.New(fault.CodeInvalidInput, "unknown project %q; no projects are registered yet (atask init or atask project add NAME)", selector)
	}
	return fault.New(fault.CodeInvalidInput, "unknown project %q; registered projects: %s (to add it: atask init --path DIR for a repository, or atask project add NAME without one)", selector, strings.Join(names, ", "))
}

// manager returns the Git workspace manager for a project.
func (e *Engine) manager(p project.Project) workspace.Manager {
	root := p.WorkspaceRoot
	if root == "" {
		root = filepath.Join(e.wsRoot, string(p.ID))
	}
	return workspace.Manager{Repo: p.RootPath, Root: root, Switch: e.swt}
}

// reconcile closes runs and jobs whose owners' leases expired so that no
// phantom "verifying" state survives a crash. It is idempotent, and on a
// board with nothing to reconcile it is one read: the write transaction
// opens only when a read says there is something to close.
func (e *Engine) reconcile(ctx context.Context) error {
	now := e.now()
	var pending bool
	if err := e.store.Read(ctx, func(tx *sqlite.Tx) (err error) {
		pending, err = tx.ReconcilePending(now)
		return err
	}); err != nil || !pending {
		return err
	}
	var n int64
	err := e.store.Write(ctx, func(tx *sqlite.Tx) error {
		var err error
		n, err = tx.ReconcileRuns(now)
		return err
	})
	if err == nil && n > 0 {
		e.notify()
	}
	return err
}

// effectivePolicy merges a task's checks with the project regression
// checks; the two namespaces never overlap by construction.
func effectivePolicy(t task.Task, _ project.Project) verification.Policy {
	return verification.Merge(t.Verification, t.Verification.Regression)
}

func sandboxConfigOf(cfg Config) (proof.SandboxConfig, error) {
	if cfg.Sandbox != nil {
		return *cfg.Sandbox, nil
	}
	return loadSandboxConfig()
}
