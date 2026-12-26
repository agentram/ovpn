package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/store/local"
)

// refuseUnacceptedServer stops changes on an adopted server while its differences are not accepted.
func (a *App) refuseUnacceptedServer(srv model.Server) error {
	differences, err := a.store.AdoptDifferences(a.ctx, srv.ID)
	if err != nil || len(differences) == 0 {
		return err
	}
	return &detailedError{code: "SERVER_NOT_ACCEPTED", detail: fmt.Errorf("%s was adopted with %s that nobody accepted yet", srv.Name, counted(len(differences), "difference"))}
}

// waitingServers returns the refusal for each adopted server whose differences nobody accepted yet.
func (d *deskControl) waitingServers(ctx context.Context, servers []model.Server) (map[string]error, error) {
	if len(servers) == 0 {
		return nil, nil // Some commands work without a workspace.
	}
	store, err := local.OpenReadOnly(ctx, d.dataDir)
	if err != nil {
		return nil, operations.ErrUnavailable
	}
	defer store.Close()
	reader := &App{ctx: ctx, store: store}
	waiting := map[string]error{}
	for _, srv := range servers {
		if err := reader.refuseUnacceptedServer(srv); errtext.Code(err) == "SERVER_NOT_ACCEPTED" {
			waiting[srv.Name] = err
		} else if err != nil {
			return nil, operations.ErrUnavailable
		}
	}
	return waiting, nil
}

// waitingNames lists the adopted servers whose differences nobody accepted yet.
func (a *App) waitingNames() ([]string, error) {
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, srv := range servers {
		if err := a.refuseUnacceptedServer(srv); errtext.Code(err) == "SERVER_NOT_ACCEPTED" {
			names = append(names, srv.Name)
		} else if err != nil {
			return nil, err
		}
	}
	return names, nil
}

// waitingNote says that a command left out the adopted servers that wait, or is empty.
func waitingNote(names []string, effect string) string {
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("note: %s was adopted and waits for your answer, so %s. To take it into use: `xraykeeper server adopt --accept %s`", strings.Join(names, ", "), effect, quoted(names[0]))
}

// leftOut is the note for an operation on all servers in use.
func (a *App) leftOut(plan operations.Plan) string {
	all, _ := strconv.ParseBool(plan.Request.Values["all"])
	effect := "this change does not reach it, and people keep their present access there"
	switch {
	case plan.Action == "update.apply" && all:
		effect = "it is not updated"
	case !userGlobalMutation(subscriptionUserAction(plan.Action)):
		return ""
	}
	names, err := a.waitingNames()
	if err != nil {
		return ""
	}
	return waitingNote(names, effect)
}

// sayLeftOut prints the note in the terminal, apart from the output, which can be a link for a script.
// Desk gets it with the result.
func (a *App) sayLeftOut(ctx context.Context, out io.Writer, plan operations.Plan) {
	store, err := local.OpenReadOnly(ctx, a.dataDir)
	if err != nil {
		return
	}
	defer store.Close()
	if note := (&App{ctx: ctx, store: store}).leftOut(plan); note != "" {
		fmt.Fprintln(out, note)
	}
}

func firstName(waiting map[string]error) string {
	return slices.Min(slices.Collect(maps.Keys(waiting)))
}

// refuseWaiting stops a command that would change a server which waits, or make keys that it could not
// join later. Records of it may change: the acceptance compares again.
func refuseWaiting(waiting map[string]error, action *operations.Action, request operations.Request) error {
	if len(waiting) == 0 || !action.Mutation {
		return nil
	}
	id := action.ID
	apply, _ := strconv.ParseBool(request.Values["apply"])
	all, _ := strconv.ParseBool(request.Values["all"])
	profile := ""
	if len(request.Arguments) > 1 {
		profile = model.NormalizeTransportProfile(request.Arguments[1])
	}
	switch {
	case id == "user.reconcile" && !apply:
		return nil
	case (id == "server.profile.enable" || id == "server.profile.switch") && profile == model.TransportProfileVLESSEncXHTTP:
		// It can make a key for all servers, which the next adopted server then does not have.
		return waiting[firstName(waiting)]
	case id == "server.add", id == "user.reconcile" && request.Values["to-server"] == "" && all:
		return waiting[firstName(waiting)]
	case id == "server.remove", id == "server.backup", id == "stats.sync", strings.HasPrefix(id, "server.set-"), strings.HasPrefix(id, "server.profile."), strings.HasPrefix(id, "observe."),
		strings.HasPrefix(id, "user.") && id != "user.reconcile" && !strings.HasPrefix(id, "user.debug."):
		return nil
	}
	named := slices.Clone(request.Arguments)
	for _, field := range []string{"server", "proxy", "backend", "from-server", "to-server"} {
		named = append(named, request.Values[field])
	}
	for _, name := range named {
		if err := waiting[strings.TrimSpace(name)]; err != nil {
			return err
		}
	}
	return nil
}
