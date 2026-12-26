package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/logx"
	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/realitytarget"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
)

type App struct {
	serverArch      map[string]string // processor types that this command has read
	sharedContent   string
	sharedData      json.RawMessage
	internal        bool
	writer          io.Writer
	operationTarget int64
	// haApply lets an HA entry deploy with no backends; only ha-apply stops routing that way.
	haApply bool
	// runtimeChanged is set once a deploy began to replace the live runtime of its server.
	runtimeChanged bool
	// deployForUser is set while a user change deploys because the agent refused it. The operator did
	// not ask for a deploy, so it does not send the subscriptions that wait after an import.
	deployForUser bool
	// live receives the steps of a long operation while it runs; nil keeps them in the result.
	live io.Writer
	// warnings are the texts that the operator must see also when the operation fails.
	warnings []string
	// restoreArchive is the backup on the server that a failed update or deploy returns to.
	restoreArchive string
	// readSettings holds settings that a preview read from servers and must not save, by server ID.
	readSettings map[int64]map[string]string
	// allowEmptyDelivery lets server init finish when subscriptions were not copied.
	allowEmptyDelivery bool
	ctx                context.Context
	store              *local.Store
	dataDir            string
	dryRun             bool
	repoRoot           string
	logger             *slog.Logger
	logLevel           string
	debug              bool
	verbose            bool
	remoteHTTPHook     func(model.Server, string, string, any) ([]byte, error)
	remoteExecHook     func(ssh.Config, time.Duration, string) (ssh.Result, error)
	remoteFileHook     func(cfg ssh.Config, localPath, script string) error
	// ownedMux is the SSH connection sharer this App opened for a top-level command.
	ownedMux *ssh.Mux
	// dryRunAgentToken is the unsaved agent token a preview renders with.
	dryRunAgentToken string
	// scratch holds files a command must not keep; see tempDir.
	scratch   string
	scratchMu sync.Mutex
	// closing stops new scratch files once a signal removed them.
	closing bool
	// ownsStore marks a store the root command opened and closes when the command ends.
	ownsStore bool
	// stopSignals ends the signal cleanup of a dry run.
	stopSignals func()
	// offlineSSH turns SSH into no-ops without the dry-run rules for local state, for tests and for
	// the preview of adopt.
	offlineSSH bool
	// lockHook replaces the lock on a server in tests.
	lockHook  func(ssh.Config) (func(), error)
	sleepHook func(time.Duration)
	// deliveryCheckHook replaces the HTTPS checks of the subscription service in tests.
	deliveryCheckHook func(origin, link string) error
	// realityCheckOptions points the REALITY target checks of this computer to local sites in tests.
	realityCheckOptions realitytarget.Options
	// verifiedProxyRoutes holds the backends an ha-apply entry deploy rendered. The entry's
	// routes shrink to them only after the operation verifies the entry; until then they keep
	// the union of the old and new backends.
	verifiedProxyRoutes []int64
	// changeTargets, savingUserChange, resumingChange, skipMissingUsers and beforeUserSave
	// steer the step of the coordinator that saves a user change for all its servers.
	changeTargets    []int64
	savingUserChange bool
	resumingChange   bool
	// changedSincePlan is set when a resumed change finds a workspace that is not the one of its
	// plan: either the change is saved already, or somebody changed something else later.
	changedSincePlan bool
	// extraUsers answers what to do with users that only a disabled server has.
	extraUsers string
	// acceptingServer is set while the operator accepts the differences of an adopted server.
	acceptingServer bool
	// bundleDir is where the preview of adopt renders; empty for the usual temporary folder. This
	// preview shows what later deploys do, so the variables of this terminal do not count.
	bundleDir string
	// workspaceArchive is the archive made before a user change was saved; every server of the
	// change refers to it.
	workspaceArchive *workspaceArchive
	skipMissingUsers bool
	beforeUserSave   func() error
	// appliedUsers are the waiting user changes that the last apply or deploy carried. They
	// are forgotten after the server is verified.
	appliedUsers []local.PendingUserChange
}

// sshMuxAnnotation marks a long-running command whose jobs share SSH connections per job
// instead of for the whole command.
const sshMuxAnnotation = "xraykeeper.ssh-mux"

var errRuntimeQuotaBlocked = errors.New("runtime add skipped: user is blocked by quota")

// NewRootCmd builds the root `xraykeeper` command, wiring global flags and lazily opening local state in PersistentPreRunE.
func NewRootCmd() *cobra.Command {
	return newRootCmd(&App{ctx: context.Background()})
}

func newRootCmd(app *App) *cobra.Command {
	defaultDataDir := app.dataDir
	if defaultDataDir == "" {
		defaultDataDir = util.DefaultDataDir()
	}
	cmd := &cobra.Command{
		Use:   "xraykeeper",
		Short: "xraykeeper manages self-hosted Xray VLESS+REALITY servers over SSH",
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if app.debug || app.verbose {
				app.logLevel = "debug"
			}
			level, err := logx.ParseLevel(app.logLevel)
			if err != nil {
				return err
			}
			app.logger = logx.NewTextLogger(level).With("component", "xraykeeper-cli")
			slog.SetDefault(app.logger)
			ctx := cmd.Context()
			if ssh.MuxFrom(ctx) == nil && cmd.Annotations[sshMuxAnnotation] != "per-job" {
				// One SSH connection per server for the whole command (#108).
				app.ownedMux = ssh.NewMux()
				ctx = ssh.WithMux(ctx, app.ownedMux)
			}
			if app.logLevel == "debug" {
				ctx = progress.With(ctx, progress.Writer(os.Stderr))
			}
			cmd.SetContext(ctx)
			app.ctx = ctx
			app.logger.Debug("starting command", "command", cmd.CommandPath(), "dry_run", app.dryRun)
			if app.dryRun && app.stopSignals == nil {
				// Before any snapshot exists, so an interrupt never leaves one behind.
				app.removeOnSignal()
			}
			if cmd.Annotations["xraykeeper.local-state"] == "none" || completes(cmd) {
				return nil
			}
			if app.dataDir == "" {
				app.dataDir = util.DefaultDataDir()
			}
			if app.dryRun {
				// A preview never creates a workspace (#110).
				if info, err := os.Stat(app.dataDir); err != nil || !info.IsDir() {
					return fmt.Errorf("no local state at %s; --dry-run does not create it", app.dataDir)
				}
			} else if err := util.EnsurePrivateDir(app.dataDir); err != nil {
				return fmt.Errorf("ensure data dir %s: %w", app.dataDir, err)
			}
			wd, _ := os.Getwd()
			repoRoot, err := resolveRepoRoot(wd)
			if err != nil {
				return err
			}
			open := local.Open
			if app.dryRun {
				// A preview must leave local state as it found it (#107): it reads a migrated
				// temporary copy of the database (#110).
				open = local.OpenForDryRun
			}
			st, err := open(app.ctx, app.dataDir)
			if err != nil {
				return fmt.Errorf("open local store: %w", err)
			}
			app.store = st
			app.ownsStore = true
			app.repoRoot = repoRoot
			app.logger.Debug("command context initialized", "data_dir", app.dataDir, "repo_root", app.repoRoot)
			return nil
		},
		PersistentPostRun: func(cmd *cobra.Command, args []string) {
			if app.store != nil {
				_ = app.store.Close()
			}
			if app.logger != nil {
				app.logger.Debug("command completed", "command", cmd.CommandPath())
			}
		},
	}
	cmd.PersistentFlags().StringVar(&app.dataDir, "data-dir", defaultDataDir, "xraykeeper local data directory")
	cmd.PersistentFlags().BoolVar(&app.dryRun, "dry-run", false, "preview actions without changing remote resources or local state")
	cmd.PersistentFlags().StringVar(&app.logLevel, "log-level", "info", "Log level: debug|info|warn|error")
	cmd.PersistentFlags().BoolVar(&app.debug, "debug", false, "Enable debug logs (shorthand for --log-level=debug)")
	cmd.PersistentFlags().BoolVar(&app.verbose, "verbose", false, "Enable debug logs (alias for --debug)")

	cmd.AddCommand(app.setupCmd())
	cmd.AddCommand(app.serverCmd())
	cmd.AddCommand(app.doctorCmd())
	cmd.AddCommand(app.userCmd())
	cmd.AddCommand(app.subscriptionCmd())
	cmd.AddCommand(app.statsCmd())
	cmd.AddCommand(app.configCmd())
	cmd.AddCommand(app.deployCmd())
	cmd.AddCommand(app.restartCmd())
	cmd.AddCommand(app.updateCmd())
	cmd.AddCommand(app.workspaceCmd())
	cmd.AddCommand(app.versionCmd())
	cmd.AddCommand(app.machineCmd())
	cmd.AddCommand(app.observeCmd())
	attachOperationHandlers(cmd, app)
	// A setup failure skips RunE and its cleanup, so undo the setup here.
	setup := cmd.PersistentPreRunE
	cmd.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		if err := setup(c, args); err != nil {
			app.closeOwnedStore()
			app.closeOwnedMux()
			app.removeTempDir()
			app.stopSignalCleanup()
			return err
		}
		return nil
	}
	wrapCommands(cmd, app)
	refuseUnknownCommands(cmd)
	// Execute prints errors, and usage only belongs to a command that was typed wrong.
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	return cmd
}

// completes reports commands of the shell completion, which need no workspace.
func completes(cmd *cobra.Command) bool {
	return cmd.Name() == cobra.ShellCompRequestCmd || cmd.HasParent() && cmd.Parent().Name() == "completion"
}

// Execute runs the command line and returns its exit status. An error is printed once: what
// happened, what to do next, and the code.
func Execute() int { return execute(NewRootCmd(), os.Stderr) }

func execute(root *cobra.Command, stderr io.Writer) int {
	cmd, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	if cmd.Annotations[ownErrors] != "" {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stderr, errtext.Format(err))
	if cmd.Annotations[startedAnnotation] == "" && errtext.Code(err) == "" {
		fmt.Fprintf(stderr, "Help: %s --help\n", cmd.CommandPath())
	}
	return 1
}

const (
	// ownErrors marks a command whose errors are read by a program.
	ownErrors = "xraykeeper.own-errors"
	// startedAnnotation marks a command whose arguments were accepted.
	startedAnnotation = "xraykeeper.started"
)

// refuseUnknownCommands makes a group of commands fail for a name that it does not have. Cobra
// prints the help and succeeds.
func refuseUnknownCommands(command *cobra.Command) {
	for _, child := range command.Commands() {
		if child.HasSubCommands() && !child.Runnable() {
			child.Args = func(cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return nil
				}
				message := fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath())
				if names := cmd.SuggestionsFor(args[0]); len(names) > 0 {
					message += "; did you mean " + strings.Join(names, " or ") + "?"
				}
				return errors.New(message)
			}
			child.Run = func(cmd *cobra.Command, _ []string) { _ = cmd.Help() }
			child.SuggestionsMinimumDistance = 2
			if child.Annotations == nil {
				child.Annotations = map[string]string{}
			}
			child.Annotations["xraykeeper.local-state"] = "none"
		}
		refuseUnknownCommands(child)
	}
}

// wrapCommands closes the SSH connections and removes the scratch files of a top-level
// command when it ends, and turns the read-only store error of a dry run into a clear
// refusal for commands that change local state and have no preview.
func wrapCommands(command *cobra.Command, a *App) {
	if original := command.RunE; original != nil {
		command.RunE = func(cmd *cobra.Command, args []string) error {
			if cmd.Annotations == nil {
				cmd.Annotations = map[string]string{}
			}
			cmd.Annotations[startedAnnotation] = "yes"
			// Deferred first, so it runs last: an interrupt during the cleanup below
			// still removes the copies.
			defer a.stopSignalCleanup()
			defer a.closeOwnedMux()
			defer a.removeTempDir()
			// Cobra skips the post-run hook when RunE fails, and a dry-run store is a
			// copy of the workspace that must not outlive the command.
			defer a.closeOwnedStore()
			err := original(cmd, args)
			if err != nil && a.dryRun && local.IsReadOnlyError(err) {
				return fmt.Errorf("%s changes local state and has no --dry-run preview; the workspace database was not changed, run it without --dry-run to apply it: %w", cmd.CommandPath(), err)
			}
			return err
		}
	}
	for _, child := range command.Commands() {
		wrapCommands(child, a)
	}
}

// closeOwnedMux stops the SSH connections a top-level command opened.
func (a *App) closeOwnedMux() {
	if a.ownedMux != nil {
		a.ownedMux.Close()
		a.ownedMux = nil
	}
}

// closeOwnedStore closes the store the root command opened.
func (a *App) closeOwnedStore() {
	if a.ownsStore && a.store != nil {
		_ = a.store.Close()
		a.store = nil
		a.ownsStore = false
	}
}

// stopSignalCleanup ends the dry-run signal handling once every copy is removed.
func (a *App) stopSignalCleanup() {
	if a.stopSignals != nil {
		a.stopSignals()
		a.stopSignals = nil
	}
}

// exitOnSignal ends the process after a signal; tests replace it.
var exitOnSignal = os.Exit

// stopSignals returns the signals that end a command, without those that the process was started to
// ignore, as under nohup.
func stopSignals() []os.Signal {
	var watched []os.Signal
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			watched = append(watched, sig)
		}
	}
	return watched
}

// removeOnSignal removes the dry-run copies of the workspace and the scratch files when
// the command is interrupted, as the process then ends without running its defers.
// Signals the process was started with ignored, as under nohup, stay ignored.
func (a *App) removeOnSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, stopSignals()...)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-signals:
			a.scratchMu.Lock()
			a.closing = true
			a.scratchMu.Unlock()
			local.RemoveSnapshots()
			a.removeTempDir()
			code := 130
			if s, ok := sig.(syscall.Signal); ok {
				code = 128 + int(s)
			}
			exitOnSignal(code)
		case <-done:
		}
	}()
	a.stopSignals = sync.OnceFunc(func() {
		signal.Stop(signals)
		close(done)
	})
}

// tempDir returns a private directory for files a command must not keep, removed when
// the top-level command ends.
func (a *App) tempDir() (string, error) {
	a.scratchMu.Lock()
	defer a.scratchMu.Unlock()
	if a.closing {
		return "", errors.New("the command is stopping")
	}
	if a.scratch == "" {
		dir, err := os.MkdirTemp("", "xraykeeper-cmd-")
		if err != nil {
			return "", err
		}
		a.scratch = dir
	}
	return a.scratch, nil
}

func (a *App) removeTempDir() {
	a.scratchMu.Lock()
	defer a.scratchMu.Unlock()
	if a.scratch != "" {
		_ = os.RemoveAll(a.scratch)
		a.scratch = ""
	}
}

func (a *App) output() io.Writer {
	if a.writer != nil {
		return a.writer
	}
	return os.Stdout
}

func outputOrDefault(writers []io.Writer) io.Writer {
	if len(writers) > 0 && writers[0] != nil {
		return writers[0]
	}
	return os.Stdout
}
