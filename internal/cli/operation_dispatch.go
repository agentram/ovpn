package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/operations"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// waitForJob gives a cancelled job time to finish what it is writing. It reports whether the job
// ended.
func waitForJob(service *operations.Service, id string, limit time.Duration) bool {
	for deadline := time.Now().Add(limit); ; time.Sleep(50 * time.Millisecond) {
		if row, err := service.Job(id); err != nil || row.State != "queued" && row.State != "running" {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// Both entry points execute the same registered management handlers under the
// operation coordinator. Structured inputs do not cross a shell boundary.
func attachOperationHandlers(root *cobra.Command, a *App) {
	definitions := map[string]operations.Action{}
	for _, action := range commandCatalog(root) {
		definitions[action.ID] = action
	}
	var wrap func(*cobra.Command)
	wrap = func(command *cobra.Command) {
		id := actionID(command)
		if original := command.RunE; original != nil && definitions[id].Mutation {
			command.RunE = func(command *cobra.Command, args []string) error {
				if a.internal || a.dryRun {
					return original(command, args)
				}
				request := operations.Request{Action: id, Values: map[string]string{}, Arguments: args}
				command.Flags().Visit(func(flag *pflag.Flag) {
					if root.PersistentFlags().Lookup(flag.Name) == nil {
						request.Values[flag.Name] = flag.Value.String()
					}
				})
				journalDir := a.dataDir
				if command.Annotations["xraykeeper.local-state"] == "none" {
					if dir := request.Values["bundle-dir"]; dir != "" {
						journalDir = dir
					} else {
						return original(command, args)
					}
				}
				ctx := command.Context()
				restoreSignals := func() {}
				if returnsToBackup(id) || savedUserChange(id) {
					// An interrupted update or deploy still returns its server to the backup, and
					// an interrupted user change says that it is saved.
					ctx, restoreSignals = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
				}
				defer restoreSignals()
				service := operations.New(ctx, journalDir, &deskControl{dataDir: a.dataDir, template: a})
				defer service.Close()
				plan, err := service.Plan(command.Context(), request)
				if errors.Is(err, errDeliveryHostActive) && len(args) > 0 {
					action := "cleanup"
					switch id {
					case "server.remove":
						action = "removal"
					case "server.disable":
						action = "taking it out of use"
					}
					return deliveryHostError(args[0], action)
				}
				if err != nil {
					return errorDetail(err)
				}
				job, err := service.Start(command.Context(), operations.Start{PlanID: plan.ID, Digest: plan.Digest, Key: operationRequestKey(), Confirmed: true})
				if err != nil {
					return err
				}
				a.sayLeftOut(command.Context(), command.ErrOrStderr(), plan)
				done, interrupted := ctx.Done(), false
				ticker := time.NewTicker(50 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-done:
						_ = service.Cancel(job.ID)
						if !returnsToBackup(id) && !savedUserChange(id) {
							return ctx.Err()
						}
						// From here a second signal ends the process at once.
						restoreSignals()
						const stopping = "Stopping. A server in the middle of a change returns to the backup first; wait for it."
						if savedUserChange(id) {
							// A user change can end in a deploy, which returns to the backup.
							if !waitForJob(service, job.ID, 2*time.Second) {
								fmt.Fprintln(a.output(), stopping)
								waitForJob(service, job.ID, updateRollbackTimeout)
							}
							if err := a.savedChangeStopped(plan); err != nil {
								return err
							}
							return ctx.Err()
						}
						done, interrupted = nil, true
						fmt.Fprintln(a.output(), stopping)
					case <-ticker.C:
						row, err := service.Job(job.ID)
						if err != nil {
							return err
						}
						switch row.State {
						case "queued", "running":
							continue
						}
						if row.State != "succeeded" && userGlobalMutation(subscriptionUserAction(id)) {
							if err := a.partialUserChange(plan, row, service.TargetFailure); err != nil {
								if result, e := service.Result(job.ID); e == nil && result.Warnings != "" {
									fmt.Fprintln(a.output(), result.Warnings)
								}
								return err
							}
						}
						if result, err := service.Result(job.ID); err == nil {
							if result.Text != "" {
								fmt.Fprintln(a.output(), result.Text)
							}
							if result.Content != "" {
								fmt.Fprintln(a.output(), result.Content)
							}
						}
						if row.State != "succeeded" {
							if err := failedSteps(row, service.TargetFailure); err != nil {
								return err
							}
							if original := service.Failure(job.ID); original != nil {
								return errorDetail(original)
							}
							if interrupted && id == "update.apply" {
								return errors.New("the update was interrupted; run `xraykeeper update` to see the servers")
							}
							if interrupted {
								return errors.New("the command was interrupted; run `xraykeeper doctor <server>` to see the server")
							}
							return &detailedError{code: row.Code, detail: fmt.Errorf("%s did not finish (%s)", command.CommandPath(), row.State)}
						}
						return nil
					}
				}
			}
		}
		for _, child := range command.Commands() {
			wrap(child)
		}
	}
	wrap(root)
}

// failedSteps says for each server that failed why, or returns nil when no step kept a reason.
func failedSteps(job operations.Job, cause func(job, target string) error) error {
	code, lines := "", []string{}
	for _, step := range job.Steps {
		err := cause(job.ID, step.Target.ID)
		if err == nil {
			continue
		}
		if code == "" {
			if code = errtext.Code(err); code == "" {
				code = step.Code
			}
		}
		text := errtext.Message(errorDetail(err))
		if step.Target.Name != "" && len(job.Steps) > 1 {
			text = step.Target.Name + ": " + text
		}
		lines = append(lines, text)
	}
	if len(lines) == 0 {
		return nil
	}
	return &detailedError{code: code, detail: errors.New(strings.Join(lines, "\n"))}
}

func operationRequestKey() string { return strings.ReplaceAll(uuid.NewString(), "-", "") }
